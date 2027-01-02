"""Writes the BuildStream elements that Bonanza should build to a lockfile.

Usage, from the directory of a project, with BuildStream 2.8's Python:

    python3 resolve.py <settings.json> <output>

Files that a project gets by way of junctions, which elements have as sources, go to
the directory junctions next to the output.

The settings are:

    targets             elements to build, including what these need. If empty, these
                        are what BuildStream builds by default
    options             options of the project, by name
    jobs                numbers of jobs, by the name of an element, instead of the one
                        in BuildStream's configuration. Elements that use the jobserver
                        of the worker ignore both
    command-changes     for each element with commands that need it, regular
                        expressions with their replacements

BuildStream itself loads the project, so that includes, options, variables and
junctions have the meaning that it gives to them. What remains is the sources to
obtain, the order in which to stage dependencies, and the commands to run.
"""

import contextlib
import io
import json
import os
import re
import shutil
import sys

from buildstream import BuildElement, Element, ScriptElement, utils
from buildstream._frontend.app import App
from buildstream.types import _PipelineSelection, _Scope

import compositions

COMMAND_GROUPS = ["configure-commands", "build-commands", "install-commands", "strip-commands"]

JOBS_VARIABLES = ["CARGO_BUILD_JOBS", "GOMAXPROCS", "JOBS", "MAKEFLAGS", "MAXJOBS", "OMP_NUM_THREADS"]


def private(obj, cls, name):
    return getattr(obj, "_%s__%s" % (cls, name))


def urls(source, url):
    """All locations of a URL that has an alias, mirrors first."""
    alias, colon, path = url.partition(":")
    uris = source._get_project().get_alias_uris(alias, first_pass=False, tracking=False) if colon else []
    return [uri._mirror + path for uri in uris] or [url]


def escape_go(path):
    """Module proxies may not distinguish upper case from lower case."""
    return re.sub("[A-Z]", lambda m: "!" + m[0].lower(), path)


def resolve_crate(source, crate):
    result = {"name": crate.name, "version": crate.version}
    if hasattr(crate, "commit"):
        return result | {
            "urls": urls(source, crate.repo_mirrored),
            "commit": crate.commit,
            "repo": source.translate_url(crate.repo, primary=False),
            "query": crate.query or {},
        }
    url = source.url + "%s/%s-%s.crate" % (crate.name, crate.name, crate.version)
    return result | {"urls": urls(source, url), "sha256": crate.sha}


def main_path(project, path):
    """Returns where the main project has a file of a project, or None if it doesn't."""
    if not project.junction:
        return path
    sources = list(project.junction.sources())
    if any(source.get_kind() != "local" for source in sources):
        return None
    path = os.path.normpath(os.path.join(project.junction.path or "", path))
    parent = project.junction._get_project()
    for source in reversed(sources):
        directory = os.path.normpath((source._directory or "").strip("/"))
        if not os.path.isdir(os.path.join(parent.directory, source.path)):
            directory = os.path.join(directory, os.path.basename(source.path))
        relative = os.path.relpath(path, directory)
        original = os.path.normpath(os.path.join(source.path, relative))
        if relative.split("/")[0] != ".." and os.path.lexists(os.path.join(parent.directory, original)):
            return main_path(parent, original)
    return None


def local_files(source, output):
    """Copies files that aren't part of the main project, as it gets them by way of a junction."""
    project = source._get_project()
    path = main_path(project, source.path)
    if path is not None:
        return {"path": path}
    junction = re.sub(r"[^\w.-]", "_", project.junction._get_full_name())
    original = os.path.join(project.directory, source.path)
    copy = os.path.join(os.path.dirname(os.path.abspath(output)), "junctions", junction, source.path)
    if os.path.isdir(original):
        shutil.copytree(original, copy, symlinks=True, dirs_exist_ok=True)
    else:
        os.makedirs(os.path.dirname(copy), exist_ok=True)
        shutil.copy(original, copy)
    return {"path": source.path, "junction": junction}


def resolve_source(source, output):
    kind = source.get_kind()
    result = {"kind": kind}
    if source._directory:
        result["directory"] = source._directory.strip("/")
    if not source.is_resolved():
        # BuildStream refuses to build it too, as what it gets could differ each time.
        return result | {"no_ref": True}
    if kind == "docker":
        result |= {"registry": source.registry_url, "image": source.image.strip("/"), "digest": source.digest}
    elif kind == "git_repo":
        tag, depth, commit = re.fullmatch(r"(?:(.*)-(\d+)-g)?([0-9a-f]{40})", source.ref).groups()
        result |= {"urls": urls(source, source.url), "commit": commit}
        if tag:
            result |= {"tag": tag, "depth": int(depth)}
    elif kind == "git_module":
        result |= {"urls": urls(source, source.original_url), "commit": source.mirror.ref, "path": source.path}
    elif kind in ("anitya", "cpan"):
        fetcher = source.fetcher
        result |= {"urls": urls(source, fetcher.url + (fetcher.suffix or "")), "sha256": fetcher.sha256sum}
        if getattr(source, "exclude", None):
            result["exclude"] = list(source.exclude)
    elif kind == "pypi":
        fetcher = source.fetcher
        result |= {"urls": urls(source, fetcher.url + fetcher.suffix), "sha256": fetcher.sha256sum}
    elif kind == "cargo2":
        result |= {
            "vendor_dir": source.vendor_dir,
            "registry": source.translate_url(source.url),
            "files": [resolve_crate(source, crate) for crate in source.crates],
        }
    elif kind == "go_mod_vendor":
        result["files"] = [{
            "module": m["module"],
            "version": m["version"],
            "urls": [
                # An alias may already end with a slash.
                re.sub("(?<!:)//+", "/", url)
                for url in urls(source, "%s/%s/@v/%s.zip" % (
                    source.proxy_url.rstrip("/"), escape_go(m["module"]), escape_go(m["version"])))
            ],
            "sha256": m["sha256sum"],
        } for m in source.ref]
    elif kind in ("tar", "zip", "remote"):
        result |= {"urls": urls(source, source.original_url), "sha256": source.ref}
        if kind == "remote":
            result |= {"filename": source.filename, "executable": source.executable}
        else:
            result["base_dir"] = source.base_dir
    elif kind in ("local", "patch", "patch_queue"):
        result |= local_files(source, output)
        if kind == "patch":
            result["strip"] = source.strip_level
    else:
        # The build fails if it gets to an element that has this.
        result["unsupported"] = True
    return result


def names(elements):
    """Elements of a junction can have the same name as those of the project."""
    # Plugins get a proxy for elements other than their own.
    return [getattr(e, "_plugin", e)._get_full_name() for e in elements]


def layout(element, locations):
    """Which elements to stage where, in the order of BuildStream."""
    if not locations:
        return [["/", names(element.dependencies())]]
    return [
        [location, names(element.dependencies([d for d, _ in locations[location]]))]
        for location in sorted(locations)
    ]


def environment(element, jobs):
    result = element.get_environment()
    if jobs:
        for name in set(JOBS_VARIABLES) & set(result):
            result[name] = re.sub(r"^(-j)?\d+$", r"\g<1>%d" % jobs, result[name])
    return result


def change_commands(name, result, changes_by_pattern):
    """Applies the command-changes of an element."""
    lists = [result["public"]["integration-commands"], result.get("commands", [])]
    for old, new in changes_by_pattern.items():
        changes = 0
        for commands in lists:
            for i, command in enumerate(commands):
                commands[i], count = re.subn(old, new, command, flags=re.MULTILINE)
                changes += count
        if changes != 1:
            sys.exit("%s has %d commands that match %s" % (name, changes, old))


def resolve_element(element, output, jobs=None):
    kind = element.get_kind()
    result = {"kind": kind, "sources": [resolve_source(s, output) for s in element.sources()]}
    public = element.get_public_data("bst")
    splits = public.get_mapping("split-rules", None)
    result["public"] = {
        "integration-commands": public.get_str_list("integration-commands", []),
        "split-rules": {k: v.as_str_list() for k, v in splits.items()} if splits else {},
        "environment": environment(element, jobs),
    }
    if isinstance(element, BuildElement):
        commands = private(element, "BuildElement", "commands")
        subdir = element._command_subdir
        root = element.get_variable("build-root")
        result |= {
            "type": "build",
            "build-root": root,
            "install-root": element.get_variable("install-root"),
            "directory": "%s/%s" % (root, subdir) if subdir else root,
            "layout": layout(element, private(element, "BuildElement", "layout")),
            "commands": [c for group in COMMAND_GROUPS for c in commands[group]],
        }
        if commands["configure-commands"]:
            # How many of them don't build anything yet.
            result["configure"] = len(commands["configure-commands"])
        if private(element, "BuildElement", "digest_environment"):
            result["unsupported"] = "digest-environment"
    elif isinstance(element, ScriptElement):
        commands = private(element, "ScriptElement", "commands")
        result |= {
            "type": "script",
            "install-root": private(element, "ScriptElement", "install_root"),
            "directory": private(element, "ScriptElement", "cwd") or "/",
            "layout": layout(element, private(element, "ScriptElement", "layout")),
            "commands": [c for group in commands.values() for c in group],
        }
    elif kind in ("bazel", "bonanza"):
        # Its sources have BUILD files, see bonanza/rules/authored_element.bzl.
        result |= {"type": "bazel", "layout": layout(element, None)}
    elif kind == "import":
        result |= {"type": kind, "source": element.source, "target": element.target, "layout": []}
    elif kind == "stack":
        result |= {"type": kind, "layout": []}
    elif kind == "compose":
        result |= {
            "type": kind,
            "layout": layout(element, None),
            "include": element.include,
            "exclude": element.exclude,
            "include-orphans": element.include_orphans,
            "integrate": element.integration,
        }
    elif kind == "filter":
        result |= {
            "type": kind,
            "layout": [["/", names(element._dependencies(_Scope.BUILD, recurse=False))]],
            "include": element.include,
            "exclude": element.exclude,
            "include-orphans": element.include_orphans,
            "pass-integration": element.pass_integration,
        }
    elif kind == "flatpak_image":
        locations = private(element, "FlatpakImageElement", "layout")
        result |= {
            "type": kind,
            "layout": [[location, names(element.dependencies(locations[location]))]
                       for location in sorted(locations)],
            "directory": element.directory,
            "include": element.include,
            "exclude": element.exclude,
            "component-type": element.component_type,
            "component-ids": element.component_ids,
            "metadata": {name: dict(element.metadata[name]) for name in element.metadata.sections()},
        }
    elif kind == "collect_integration":
        result |= {
            "type": kind,
            "layout": [["/", names(e for e in element.dependencies() if e.name not in element.ignore)]],
            "path": element.script_path,
        }
    elif kind == "collect_manifest":
        # This derives from the project's files alone.
        directory = OutputDirectory()
        element.assemble(directory)
        result |= {"type": "files", "layout": [], "files": directory.files}
    elif kind == "check_forbidden":
        element.assemble(None)
        result |= {"type": "files", "layout": [], "files": {}}
    else:
        result |= {"unsupported": "elements of kind " + kind, "layout": layout(element, None)}
    return result


class OutputDirectory:
    """Stands in for the sandbox of elements that just write files."""

    def __init__(self, path="", files=None):
        self.path = path
        self.files = {} if files is None else files

    def get_virtual_directory(self):
        return self

    def open_directory(self, path, create=False):
        return OutputDirectory(self.path + path.strip("/") + "/", self.files)

    def exists(self, name):
        return self.path + name in self.files

    @contextlib.contextmanager
    def open_file(self, name, mode):
        output = io.StringIO()
        yield output
        self.files[self.path + name] = output.getvalue()


def get_public_data(element, domain):
    """Does not need the artifact, which only elements that replace the data have."""
    changed = private(element, "Element", "dynamic_public")
    return (changed or private(element, "Element", "public")).get_mapping(domain, None)


def set_public_data(element, domain, data):
    if private(element, "Element", "dynamic_public") is None:
        element._Element__dynamic_public = private(element, "Element", "public").clone()
    element._Element__dynamic_public[domain] = data


def build_order(elements):
    """Returns the names of elements, with those that others need first.

    It hardly depends on others whether one element precedes another."""
    depths = {}

    def depth(name):
        if name not in depths:
            depths[name] = 1 + max(
                (depth(d) for _, names in elements[name].get("layout", []) for d in names if d in elements), default=0)
        return depths[name]

    # Depths of elements are at most those of BuildStream, which recurses as well.
    return sorted(elements, key=lambda name: (depth(name), name))


def main():
    settings_path, output = sys.argv[1:]
    with open(settings_path, encoding="utf-8") as f:
        settings = json.load(f)
    app = App.create({
        "no_interactive": True, "colors": False, "directory": "", "config": "",
        "log_file": "", "option": list(settings["options"].items()),
    })
    # The file system of Bonanza's workers doesn't permit it. Nothing reads who owns files.
    utils._set_deterministic_user = lambda directory: None
    Element.get_public_data = get_public_data
    Element.set_public_data = set_public_data
    elements = {}
    with app.initialized():
        targets = settings["targets"] or app.project.get_default_targets()
        for element in app.stream.load_selection(targets, selection=_PipelineSelection.ALL):
            # These have other elements, instead of files.
            if element.get_kind() in ("junction", "link"):
                continue
            name = element._get_full_name()
            elements[name] = resolve_element(element, output, settings["jobs"].get(name))
            if name in settings["command-changes"]:
                change_commands(name, elements[name], settings["command-changes"][name])
    unknown = {*settings["jobs"], *settings["command-changes"]} - set(elements)
    if unknown:
        sys.exit("There are settings for elements that aren't there: " + " ".join(sorted(unknown)))
    # Most elements have the same ones, which make up most of the lockfile.
    shared = {"environment": [], "split-rules": []}
    for element in elements.values():
        for key, values in shared.items():
            value = element["public"][key]
            if value not in values:
                values.append(value)
            element["public"][key] = values.index(value)
    compositions.expand(elements)
    with open(output, "w", encoding="utf-8") as f:
        f.write("{\n")
        for key, values in shared.items():
            f.write("%s: [\n%s\n],\n" % (json.dumps(key), ",\n".join(map(json.dumps, values))))
        f.write('"order": [\n%s\n],\n' % ",\n".join(map(json.dumps, build_order(elements))))
        f.write('"elements": {\n')
        f.write(",\n".join(
            "%s: %s" % (json.dumps(name), json.dumps(elements[name], sort_keys=True))
            for name in sorted(elements)
        ))
        f.write("\n}}\n")


if __name__ == "__main__":
    main()
