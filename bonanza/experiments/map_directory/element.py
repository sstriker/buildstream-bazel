#!/usr/bin/python3
"""The commands that the actions of element() run, each in a mount namespace of its own.

Projects see the same paths in each of them: /mnt/src has the sources, and /mnt/deps/NAME/lib
the libraries of a dependency. Only what is an input of the action exists there."""

import hashlib
import json
import os
import re
import shutil
import subprocess
import sys

SRC, DEPS, STAND_IN = "/mnt/src", "/mnt/deps", "/mnt/stand-in"
MARKER = re.compile(rb"compiler-stand-in recipe ([0-9a-f]{32})")
INCLUDE = re.compile(rb"^[ \t]*#[ \t]*include\b.*$", re.M)
IN_ROOTFS = "IN_ROOTFS" in os.environ
ENVIRONMENT = {"LC_ALL": "C", "HOME": "/mnt", "TMPDIR": "/mnt/tmp"}


def write(path, data=b""):
    os.makedirs(os.path.dirname(path), exist_ok=True)
    with open(path, "wb") as f:
        f.write(data)


def read(path):
    with open(path, "rb") as f:
        return f.read()


def copy(source, target):
    os.makedirs(os.path.dirname(target), exist_ok=True)
    # Inputs can be read-only.
    shutil.copyfile(source, target)
    os.chmod(target, 0o755 if os.stat(source).st_mode & 0o111 else 0o644)


def files(directory):
    for parent, _, names in os.walk(directory):
        for name in names:
            path = os.path.join(parent, name)
            yield os.path.relpath(path, directory), path


def run(command, **kwargs):
    result = subprocess.run(command, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, stdin=subprocess.DEVNULL, **kwargs)
    if result.returncode:
        sys.exit(result.stdout.decode(errors="replace")[-6000:] + "\nfailed: {}".format(command))


def narrow(sources, narrowed, for_configure, options, prefix, *paths):
    """Creates copies of the sources: with all contents, without those of code, and for configuring."""
    options = json.loads(options)
    for path in paths:
        name = path[len(prefix) :]
        copy(path, f"{sources}/{name}")
        if name.endswith(".c") and name not in options["kept"]:
            write(f"{narrowed}/{name}", b"".join(line + b"\n" for line in INCLUDE.findall(read(path))))
        else:
            copy(path, f"{narrowed}/{name}")
        if name in options["configure"]:
            copy(path, f"{for_configure}/{name}")
        else:
            write(f"{for_configure}/{name}")


def clear_mnt():
    """Makes /mnt empty. Without namespaces, in_rootfs.sh has one that is just for this action."""
    if not IN_ROOTFS:
        subprocess.run(["mount", "-t", "tmpfs", "none", "/mnt"], check=True)
        return
    for entry in os.scandir("/mnt"):
        if entry.is_dir(follow_symlinks=False):
            shutil.rmtree(entry.path)
        else:
            os.unlink(entry.path)


def enter(options, *directories):
    """Creates /mnt, and returns the environment of commands."""
    root = os.getcwd()
    clear_mnt()
    for path in (SRC, DEPS, STAND_IN + "/bin", STAND_IN + "/state", "/mnt/tmp"):
        os.makedirs(path)
    for directory in directories:
        for name, path in files(directory):
            copy(path, f"{SRC}/{name}")
    # Make shouldn't create anything again that comes with the sources.
    for number, (_, path) in enumerate(sorted(files(SRC), key=lambda f: not f[0].endswith((".l", ".y", ".am", ".ac")))):
        os.utime(path, (1, 1) if path.endswith((".l", ".y", ".am", ".ac")) else (2, 2))
    path = "/usr/bin:/bin"
    for index, directory in enumerate(options["programs"]):
        shutil.copytree(f"{root}/{directory}", f"/mnt/programs/{index}")
        path = f"/mnt/programs/{index}:{path}"
    for name, directory in options["interfaces"].items():
        shutil.copytree(f"{root}/{directory}", f"{DEPS}/{name}/lib")
    return ENVIRONMENT | {"PATH": path}


def configure(output, options, for_configure):
    """Runs the command that configures a project. The output is what it changes."""
    options, output = json.loads(options), os.path.abspath(output)
    environment = enter(options, for_configure)
    before = {name: read(path) for name, path in files(SRC)}
    run(["sh", "-c", options["command"]], cwd=SRC, env=environment)
    for name, path in files(SRC):
        if name.endswith((".log", ".cache")):
            continue
        if before.get(name) != read(path):
            copy(path, f"{output}/{name}")


def convert(units, generated, interface, options, narrowed, configured):
    """Runs the command that builds a project with stand-ins for the compiler and linker."""
    options = json.loads(options)
    stand_in = os.path.abspath(options["stand_in"])
    root = os.getcwd()
    environment = enter(options, narrowed, configured)
    given = {name: read(path) for name, path in files(narrowed)}
    shutil.copy(stand_in, f"{STAND_IN}/stand-in")
    for name in ("cc1", "collect2"):
        os.symlink("../stand-in", f"{STAND_IN}/bin/{name}")
    write(f"{STAND_IN}/root", SRC.encode())
    write(f"{STAND_IN}/narrowed", "\n".join(n for n in given if n.endswith(".c")).encode())
    run(["sh", "-c", options["build"]], cwd=SRC, env=environment | {"COMPILER_PATH": f"{STAND_IN}/bin"})

    recipes, needed = {}, {}

    def recipe(name):
        """Returns what a placeholder says, with everything that differs per build removed."""
        r = json.loads(read(f"{STAND_IN}/state/recipes/{name}"))
        # These name temporary files. The indices of others should remain the same.
        r["args"] = ["-O0" if a.startswith("-plugin-opt=") else a for a in r["args"]]
        if "-plugin" in r["args"]:
            index = r["args"].index("-plugin")
            r["args"][index : index + 2] = ["-O0", "-O0"]
        r["environment"] = [e for e in r["environment"] if e.split("=")[0] in ("LC_ALL", "PATH")]
        return r

    def compiled(name):
        """Describes something to compile, and returns its name."""
        if name in recipes:
            return recipes[name]
        r = recipe(name)
        data = json.dumps(r, sort_keys=True).encode()
        unit = recipes[name] = hashlib.sha256(data).hexdigest()[:16]
        write(f"{root}/{units}/compile/{unit}/recipe.json", data)
        # The conditions in narrowed files are gone, so this can be more than it uses.
        args = [r["compiler"], "-E", "-M", "-MG"]
        args += [a for i, a in enumerate(r["args"]) if i not in (r["output"], r["output"] - 1) and a not in ("-MD", "-MMD", "-MP", "/dev/null")]
        args = [a for i, a in enumerate(args) if a not in ("-MQ", "-MT", "-MF") and args[i - 1] not in ("-MQ", "-MT", "-MF")]
        listed = subprocess.run(args, cwd=r["directory"], env={}, capture_output=True, text=True, check=True).stdout
        for path in listed.replace("\\\n", " ").split(":", 1)[1].split():
            path = os.path.relpath(os.path.realpath(os.path.join(r["directory"], path)), SRC)
            if path.startswith("..") or not os.path.exists(f"{SRC}/{path}"):
                continue
            if given.get(path) == read(f"{SRC}/{path}"):
                write(f"{root}/{units}/compile/{unit}/needs/sources/{path}")
            else:
                write(f"{root}/{units}/compile/{unit}/needs/generated/{path}")
                copy(f"{SRC}/{path}", f"{root}/{generated}/{path}")
        return unit

    def linked(kind, name, inputs, description):
        """Describes something to link, from the parts that its inputs consist of."""
        unit = f"{root}/{units}/{kind}/{name}"
        for i in inputs:
            for part in [i, *i.get("members", [])]:
                part["recipes"] = [compiled(r) for r in part.get("recipes", [])]
                for r in part["recipes"]:
                    write(f"{unit}/objects/{r}")
            if i["path"].startswith(DEPS):
                dependency, _, library = os.path.relpath(i["path"], DEPS).split("/")
                write(f"{unit}/needs/deps/{dependency}/{library}")
        write(f"{unit}/recipe.json", json.dumps(description, sort_keys=True).encode())

    for name, path in sorted(files(SRC)):
        if os.path.islink(path) or path.endswith(".o"):
            continue
        data = read(path)
        markers = [m.decode() for m in MARKER.findall(data)]
        if not markers:
            continue
        if data.startswith(b"!<arch>\n"):
            members = [{"path": m, "recipes": [m]} for m in markers]
            linked("libraries", os.path.basename(name), members, {"members": members})
            copy(path, f"{root}/{interface}/{os.path.basename(name)}")
        elif data.startswith(b"\x7fELF"):
            r = recipe(markers[0])
            linked("programs", os.path.basename(name), r["inputs"].values(), r)


def place(pairs):
    """Creates /mnt with only what an action uses."""
    root = os.getcwd()
    clear_mnt()
    os.makedirs("/mnt/tmp")
    objects = {}
    for name, path in zip(pairs[::2], pairs[1::2]):
        kind, _, rest = name.partition("/")
        if kind == "objects":
            objects[rest] = f"{root}/{path}"
        elif kind == "deps":
            copy(path, "{}/{}/lib/{}".format(DEPS, *rest.split("/")))
        else:
            copy(path, f"{SRC}/{rest}")
    return objects


def compile_unit(compiler, recipe, output, *pairs):
    r, output, compiler = json.loads(read(recipe)), os.path.abspath(output), os.path.abspath(compiler)
    place(pairs)
    os.makedirs(r["directory"], exist_ok=True)
    args = list(r["args"])
    args[r["output"]] = "/mnt/tmp/code.s"
    environment = dict(e.split("=", 1) for e in r["environment"])
    program = subprocess.run([compiler, "-print-prog-name=" + os.path.basename(r["compiler"])], capture_output=True, text=True, check=True)
    run([program.stdout.strip(), *args], cwd=r["directory"], env=environment)
    run([compiler, *r.get("machine", []), "-c", "-x", "assembler", "-o", output, "/mnt/tmp/code.s"], cwd=r["directory"], env=environment)


def link_unit(compiler, recipe, output, *pairs):
    r, output = json.loads(read(recipe)), os.path.abspath(output)
    objects = place(pairs)

    def archive(members, path):
        os.makedirs(path)
        # The names of members end up in the archive.
        run(["ar", "qcSD", f"{path}/archive.a", *(objects[o] for m in members for o in m["recipes"])])
        run(["ranlib", "-D", f"{path}/archive.a"])
        return f"{path}/archive.a"

    if "members" in r:
        shutil.copy(archive(r["members"], "/mnt/tmp/output"), output)
        return
    args, more = list(r["args"]), []
    args[r["output"]] = "/mnt/tmp/program"
    for index, i in r["inputs"].items():
        if i.get("archive"):
            args[int(index)] = archive(i["members"], f"/mnt/tmp/{index}")
        elif i["recipes"]:
            args[int(index)] = objects[i["recipes"][0]]
            more += [objects[o] for o in i["recipes"][1:]]
    os.makedirs(r["directory"], exist_ok=True)
    run([r["linker"], *args, *more], cwd=r["directory"], env=dict(e.split("=", 1) for e in r["environment"]))
    shutil.copy("/mnt/tmp/program", output)


def distribute(*arguments):
    """Divides what there is to compile, together with the files that it needs."""
    *groups, units, sources, generated = arguments
    directories = {"sources": sources, "generated": generated}
    for group in groups:
        os.makedirs(f"{group}/units")
    for unit in sorted(os.listdir(f"{units}/compile")):
        group = groups[int(unit, 16) % len(groups)]
        shutil.copytree(f"{units}/compile/{unit}", f"{group}/units/{unit}")
        for name, _ in files(f"{units}/compile/{unit}/needs"):
            kind, _, path = name.partition("/")
            copy(f"{directories[kind]}/{path}", f"{group}/files/{name}")


def separately(*command):
    subprocess.run([sys.executable, os.path.abspath(__file__), *command], check=True)


def compile_group(output, compiler, group):
    os.makedirs(output, exist_ok=True)
    for unit in sorted(os.listdir(f"{group}/units")):
        needs = [a for name, _ in files(f"{group}/units/{unit}/needs") for a in (name, f"{group}/files/{name}")]
        separately("compile", compiler, f"{group}/units/{unit}/recipe.json", f"{output}/{unit}.o", *needs)


def link_all(programs, libraries, compiler, units, dependencies, *objects):
    dependencies = json.loads(dependencies)
    paths = {name.removesuffix(".o"): path for directory in objects for name, path in files(directory)}
    for kind, output in (("programs", programs), ("libraries", libraries)):
        os.makedirs(output, exist_ok=True)
        if not os.path.isdir(f"{units}/{kind}"):
            continue
        for name in sorted(os.listdir(f"{units}/{kind}")):
            unit = f"{units}/{kind}/{name}"
            pairs = [a for o, _ in files(f"{unit}/objects") for a in ("objects/" + o, paths[o])]
            for need, _ in files(f"{unit}/needs"):
                _, dependency, library = need.split("/")
                pairs += [need, f"{dependencies[dependency]}/{library}"]
            separately("link", compiler, f"{unit}/recipe.json", f"{output}/{name}", *pairs)


# These run some of the others.
if sys.argv[1] in ("compile_group", "distribute", "link_all"):
    globals()[sys.argv[1]](*sys.argv[2:])
    sys.exit()
COMMANDS = {"compile": compile_unit, "configure": configure, "convert": convert, "link": link_unit, "narrow": narrow}
if sys.argv[1] in COMMANDS and IN_ROOTFS:
    sys.argv.insert(1, "in")
elif sys.argv[1] in COMMANDS:
    os.execv("/usr/bin/unshare", ["unshare", "-rm", sys.executable, os.path.abspath(__file__), "in", *sys.argv[1:]])
COMMANDS[sys.argv[2]](*sys.argv[3:])
