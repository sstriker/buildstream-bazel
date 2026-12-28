"""Asks the build backend of a Python project what it installs.

    backend.py <output.json> [<directory for the wheel>]

This runs in the project's directory. The backend creates a wheel, as it does in
a build, except that extensions do not get compiled: setuptools tells how to do
so. In the wheel these are empty. Code that Cython generates is found by the
command that does.
"""

import configparser
import email.parser
import hashlib
import importlib
import json
import os
import re
import shutil
import sys
import sysconfig
import tempfile
import zipfile

IGNORED = {".git", ".hg", ".svn", "__pycache__"}
INCLUDE = re.compile(rb"^[ \t]*#[ \t]*include[ \t]*[<\"]([^>\"\n]+)[>\"]", re.M)
HEADER = re.compile(r".*\.(h|hh|hpp|hxx|H)")


def snapshot():
    """Files of the project, by content."""
    files = {}
    for directory, directories, names in os.walk("."):
        directories[:] = sorted(set(directories) - IGNORED)
        for name in sorted(names):
            path = os.path.relpath(os.path.join(directory, name), ".")
            if os.path.isfile(path) and not os.path.islink(path):
                with open(path, "rb") as f:
                    files[path] = hashlib.sha256(f.read()).hexdigest()
    return files


def relative(path):
    """Paths in the project are relative to it, and any others absolute."""
    path = os.path.normpath(os.path.join(os.getcwd(), os.fspath(path)))
    inside = os.path.relpath(path, os.getcwd())
    return path if inside.startswith("..") else inside


def included_files(sources, directories):
    """Files of the project that sources include, also by way of others."""
    result, queue, scanned = set(), list(sources), set()
    while queue:
        path = queue.pop()
        if path in scanned:
            continue
        scanned.add(path)
        try:
            with open(path, "rb") as f:
                names = INCLUDE.findall(f.read())
        except OSError:
            continue
        for name in names:
            for directory in [os.path.dirname(path)] + directories:
                found = os.path.normpath(os.path.join(directory, name.decode(errors="replace")))
                if not os.path.isabs(found) and os.path.isfile(found):
                    result.add(found)
                    queue.append(found)
                    break
    return result


class Recorder:
    def __init__(self):
        self.extensions, self.libraries, self.cython = [], [], []

    def patch_setuptools(self):
        try:
            from setuptools.command import build_clib, build_ext
        except ImportError:
            return
        recorder = self

        def build_extension(command, extension):
            path = command.get_ext_fullpath(extension.name)
            compiler = command.compiler
            recorder.extensions.append({
                "name": extension.name,
                "file": os.path.basename(path),
                "sources": [relative(s) for s in extension.sources],
                "depends": [relative(s) for s in extension.depends or ()],
                "include_dirs": [relative(d) for d in (extension.include_dirs or []) + (command.include_dirs or [])],
                "defines": [list(m) if len(m) == 2 else [m[0], None] for m in extension.define_macros or ()],
                "undefines": list(extension.undef_macros or ()),
                "libraries": list(extension.libraries or ()) + list(command.libraries or ()),
                "compile_args": list(extension.extra_compile_args or ()),
                "link_args": list(extension.extra_link_args or ()),
                "objects": [relative(o) for o in extension.extra_objects or ()],
                "language": extension.language or "",
                "compiler": type(compiler).__name__,
            })
            os.makedirs(os.path.dirname(path) or ".", exist_ok=True)
            with open(path, "wb"):
                pass

        def build_libraries(_, libraries):
            for name, info in libraries:
                recorder.libraries.append({
                    "name": name,
                    "sources": [relative(s) for s in info.get("sources") or ()],
                    "depends": [],
                    "include_dirs": [relative(d) for d in info.get("include_dirs") or ()],
                    "defines": [list(m) if len(m) == 2 else [m[0], None] for m in info.get("macros") or ()],
                    "compile_args": list(info.get("cflags") or ()),
                })

        build_clib.build_clib.build_libraries = build_libraries

        # Projects have commands of their own, which are based on this one. Only the
        # last class compiles: those of setuptools and Cython first generate code.
        for module in (build_ext, sys.modules.get("distutils.command.build_ext"),
                       sys.modules.get("setuptools._distutils.command.build_ext")):
            if module:
                base = [c for c in module.build_ext.__mro__ if "build_extension" in vars(c)][-1]
                base.build_extension = build_extension

    def patch_cython(self):
        try:
            from Cython.Build import Dependencies
            from Cython.Compiler import Main
        except ImportError:
            return
        recorder, original = self, Main.compile

        def compile_module(source, options=None, *args, **keywords):
            result = original(source, options, *args, **keywords)
            output = getattr(options, "output_file", None) or getattr(result, "c_file", None)
            if isinstance(source, (str, os.PathLike)) and output:
                recorder.cython.append({
                    "source": relative(source),
                    "output": relative(output),
                    "cplus": bool(getattr(options, "cplus", False)),
                    "language_level": str(getattr(options, "language_level", None) or ""),
                    "directives": {
                        k: v for k, v in (getattr(options, "compiler_directives", None) or {}).items()
                        if isinstance(v, (str, int, bool))},
                    "include_path": [relative(d) for d in getattr(options, "include_path", None) or ()],
                })
            return result

        Main.compile = compile_module
        # cythonize_one() imports it by name.
        for module in (Dependencies, sys.modules.get("Cython.Compiler.Main")):
            for name in ("compile", "cython_compile", "compile_single"):
                if getattr(module, name, None) is original:
                    setattr(module, name, compile_module)


def load_backend():
    settings = {}
    if os.path.exists("pyproject.toml"):
        import tomllib
        with open("pyproject.toml", "rb") as f:
            settings = tomllib.load(f).get("build-system", {})
    for path in reversed(settings.get("backend-path", ())):
        sys.path.insert(0, os.path.abspath(path))
    name = settings.get("build-backend", "setuptools.build_meta:__legacy__")
    module, _, attributes = name.partition(":")
    backend = importlib.import_module(module)
    for attribute in filter(None, attributes.split(".")):
        backend = getattr(backend, attribute)
    return name, backend


def locate(path, digest, project):
    """Returns the file of the project that gets installed at a path."""
    best, length = None, -1
    parts = path.split("/")
    for source in project.get(digest, ()):
        candidate = source.split("/")
        common = 0
        while common < min(len(parts), len(candidate)) and parts[-1 - common] == candidate[-1 - common]:
            common += 1
        if common > length:
            best, length = source, common
    return best if length else None


def installed_files(wheel, project, extensions):
    outputs = {e["file"] for e in extensions}
    files, metadata = [], {"METADATA": "", "entry_points.txt": ""}
    for entry in sorted(wheel.namelist()):
        directory, _, name = entry.rpartition("/")
        if directory.endswith(".dist-info") and "/" not in directory:
            if name in metadata:
                metadata[name] = wheel.read(entry).decode()
            continue
        if re.match(r"[^/]+\.(dist-info|data)/", entry):
            # Licenses, and what goes to directories other than those of Python.
            continue
        content = wheel.read(entry)
        if entry.endswith("/") or not content and name in outputs:
            continue
        item = {"path": entry, "source": locate(entry, hashlib.sha256(content).hexdigest(), project)}
        if item["source"] is None:
            try:
                item["text"] = content.decode()
            except UnicodeDecodeError:
                item["binary"] = True
        files.append(item)
    return files, metadata


def main():
    output = os.path.abspath(sys.argv[1])
    before = snapshot()
    project = {}
    for path, digest in before.items():
        project.setdefault(digest, []).append(path)
    recorder = Recorder()
    recorder.patch_setuptools()
    recorder.patch_cython()
    name, backend = load_backend()
    # The backend can load these by itself.
    recorder.patch_setuptools()
    directory = os.path.abspath(sys.argv[2]) if len(sys.argv) > 2 else tempfile.mkdtemp()
    stdout = os.dup(1)
    os.dup2(2, 1)
    wheel = backend.build_wheel(directory, {})
    os.dup2(stdout, 1)
    with zipfile.ZipFile(os.path.join(directory, wheel)) as f:
        files, metadata = installed_files(f, project, recorder.extensions)
    if len(sys.argv) <= 2:
        shutil.rmtree(directory)
    parsed = email.parser.Parser().parsestr(metadata["METADATA"])
    entry_points = configparser.ConfigParser(delimiters=("=",), interpolation=None)
    entry_points.optionxform = str
    entry_points.read_string(metadata["entry_points.txt"])
    compiled = recorder.extensions + recorder.libraries
    generated = sorted({s for e in compiled for s in e["sources"]} - before.keys())
    for extension in compiled:
        included = {f for f in included_files(extension["sources"], extension["include_dirs"]) | set(extension["depends"])
                    if os.path.isfile(f) and not os.path.isabs(f)}
        extension["headers"] = sorted(f for f in included if HEADER.fullmatch(f))
        extension["included_sources"] = sorted(f for f in included if not HEADER.fullmatch(f) and not f.endswith(".py"))
    result = {
        "backend": name,
        "name": parsed["Name"],
        "version": parsed["Version"],
        "requires": parsed.get_all("Requires-Dist") or [],
        "scripts": dict(entry_points["console_scripts"]) if "console_scripts" in entry_points else {},
        "gui_scripts": dict(entry_points["gui_scripts"]) if "gui_scripts" in entry_points else {},
        "files": files,
        "extensions": recorder.extensions,
        "libraries": recorder.libraries,
        "cython": recorder.cython,
        "python_include": sysconfig.get_path("include"),
        "generated": [s for s in generated if not os.path.isabs(s)],
    }
    with open(output, "w", encoding="utf-8") as f:
        json.dump(result, f, indent=1, sort_keys=True)


if __name__ == "__main__":
    main()
