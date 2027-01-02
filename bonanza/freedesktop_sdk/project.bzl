"""Module extension to tell which BuildStream project to build.

    bst = use_extension("@bonanza_freedesktop_sdk//:project.bzl", "bst")
    bst.project(
        name = "sdk",
        urls = ["https://..."],
        sha256 = "...",
        strip_prefix = "...",
    )

BuildStream itself loads the project, as a repository rule: includes, options, variables,
plugins and junctions then have the meaning that it gives to them. It isn't used after that.

If the root module has a project, that's the one to build. There can be a single one, as
repositories are named after elements.
"""

load(":repositories.bzl", "artifact_name")
load(":sources.bzl", "run_in_network")

def _buildstream_impl(rctx):
    for package in json.decode(rctx.read(rctx.path(rctx.attr._packages))):
        rctx.download_and_extract(
            package["url"],
            sha256 = package["sha256"],
            stripPrefix = package.get("strip_prefix", ""),
            type = "zip" if package["url"].endswith(".whl") else "",
        )
    rctx.file("BUILD.bazel", "")

buildstream = repository_rule(
    implementation = _buildstream_impl,
    doc = "BuildStream and the packages that it needs, as a directory for PYTHONPATH.",
    attrs = {
        "_packages": attr.label(
            default = "//:buildstream.json",
            doc = "For the Python of @ubuntu_rootfs. These include the plugins that projects can refer to as Python packages.",
        ),
    },
)

def _project_files_impl(rctx):
    if rctx.attr.directory:
        rctx.symlink(rctx.path(rctx.attr.directory).dirname, "project")
    else:
        rctx.download_and_extract(
            rctx.attr.urls,
            output = "project",
            sha256 = rctx.attr.sha256,
            stripPrefix = rctx.attr.strip_prefix,
        )
    rctx.file("BUILD.bazel", """exports_files(["project"], visibility = ["//visibility:public"])\n""")

project_files = repository_rule(
    implementation = _project_files_impl,
    doc = "The files of a BuildStream project, in the directory project.",
    attrs = {
        "descriptions": attr.label(doc = "The file index.json that update-descriptions wrote. Elements in there get converted without building others as a whole."),
        "directory": attr.label(),
        "sha256": attr.string(),
        "strip_prefix": attr.string(),
        "urls": attr.string_list(),
    },
)

# BuildStream writes to the directory of the project, and to others in $HOME. That has a
# short path, as there is a limit to those of sockets.
_LOAD = """\
set -e
script=$PWD/$1 jobs=$2 buildstream=$3 project=$4 output=$PWD
HOME=$(mktemp -d)
export HOME PYTHONPATH="$buildstream" PYTHONDONTWRITEBYTECODE=1
export XDG_CACHE_HOME="$HOME/cache" XDG_CONFIG_HOME="$HOME/config"
trap 'rm -rf "$HOME"' EXIT
mkdir "$HOME/config"
cat > "$HOME/config/buildstream.conf" <<X
artifacts: {override-project-caches: true, servers: []}
source-caches: {override-project-caches: true, servers: []}
build: {max-jobs: $jobs}
cache: {reserved-disk-space: 0}
X
# Archives don't always preserve that these are executable.
mkdir "$HOME/bin"
cp "$buildstream"/buildstream/subprojects/buildbox/* "$HOME/bin/"
# BuildStream asks this one what sandboxes there can be, which needs bubblewrap. Loading a
# project runs nothing in a sandbox.
cat > "$HOME/bin/buildbox-run" <<X
#!/bin/sh
[ "\\$1" = --capabilities ] && echo platform:OSFamily=linux
X
chmod +x "$HOME"/bin/*
export PATH="$HOME/bin:$PATH"
mkdir work
cp -R "$project/." work/
chmod -R u+w work
cd work
python3 "$script" "$output/settings.json" "$output/elements.json"
# It doesn't always fail if BuildStream does.
[ -s "$output/elements.json" ]
"""

def _loaded_elements_impl(rctx):
    if rctx.attr.elements:
        rctx.symlink(rctx.attr.elements, "elements.json")
    else:
        rctx.file("settings.json", rctx.attr.settings)
        script = rctx.path(rctx.attr._script)
        for file in [script, rctx.path(rctx.attr._compositions)]:
            rctx.file("scripts/" + file.basename, rctx.read(file))
        directories = [
            str(rctx.path(label).dirname) + path
            for label, path in {rctx.attr._buildstream: "", rctx.attr.project: "/project"}.items()
        ]
        run_in_network(rctx, ["sh", "-c", _LOAD, "load", "scripts/" + script.basename, str(rctx.attr.jobs)] + directories, directories)
        for name in ["scripts", "settings.json", "work"]:
            rctx.delete(name)
    rctx.file("BUILD.bazel", """exports_files(["elements.json"])\n""")

loaded_elements = repository_rule(
    implementation = _loaded_elements_impl,
    doc = "What there is to know about each element of a project, as elements.json. See resolve.py.",
    attrs = {
        "elements": attr.label(doc = "The file, if BuildStream has loaded the project already."),
        "jobs": attr.int(mandatory = True),
        "project": attr.label(mandatory = True, doc = "BUILD file of the project_files()."),
        "settings": attr.string(mandatory = True, doc = "The settings that resolve.py describes."),
        "_buildstream": attr.label(default = "@bst_buildstream//:BUILD.bazel"),
        "_compositions": attr.label(default = "//:compositions.py"),
        "_enter": attr.label(default = "@ubuntu_rootfs//:enter.sh"),
        "_script": attr.label(default = "//:resolve.py"),
    },
)

# Bazel has equivalents of its own for these.
_OWN_FLAGS = ["-pipe"]

def _common_flags(lock):
    """Returns the flags that most elements compile C with."""
    counts = {}
    for element in lock["elements"].values():
        if element.get("type") == "build":
            flags = lock["environment"][element["public"]["environment"]].get("CFLAGS", "")
            counts[flags] = counts.get(flags, 0) + 1
    if not counts:
        return []

    # The first of those that are as common.
    common = sorted(counts.items(), key = lambda item: -item[1])[0][0]
    return [flag for flag in common.split(" ") if flag and flag not in _OWN_FLAGS]

_SETTINGS = """\
# Flags that nearly all elements have.
COMMON_COPTS = {copts}

RUST_COMPILER = {rust}
RUST_COMPILER_PARTS = {rust_parts}

# The platform that builds are for, if BUILD files come from actions of the same build.
SINGLE_BUILD_PLATFORM = {platform}

# Names of compilers, by the element that they are named after.
STAGES = {stages}

# Elements not to convert before they get built.
WHOLE_ELEMENTS = {whole}
"""

def _sandboxes(order, elements):
    """Returns which elements have others in their sandbox, by index in the order of the build."""
    indexes = {}
    for index, name in enumerate(order):
        for dependency in {name: None for _, names in elements[name]["layout"] for name in names}:
            indexes.setdefault(dependency, []).append(index)
    return {"elements": order, "indexes": indexes}

def _project_settings_impl(rctx):
    lock = json.decode(rctx.read(rctx.path(rctx.attr.elements)))
    order = [name for name in lock["order"] if lock["elements"][name].get("type") == "build"]
    rctx.file("settings.bzl", _SETTINGS.format(
        copts = repr(_common_flags(lock)),
        platform = repr(rctx.attr.single_build_platform),
        rust = repr(rctx.attr.rust_compiler),
        rust_parts = repr(rctx.attr.rust_compiler_parts),
        stages = repr({name: artifact_name(name).removeprefix("artifact_") for name in order}),
        whole = repr({name: None for name in rctx.attr.whole}),
    ))
    rctx.file("sandboxes.json", json.encode(_sandboxes(order, lock["elements"])))
    if rctx.attr.needed:
        rctx.symlink(rctx.attr.needed, "needed.json")
    else:
        rctx.file("needed.json", json.encode({"needed": {}, "partly_known": []}))
    if rctx.attr.descriptions:
        rctx.symlink(rctx.path(rctx.attr.descriptions).dirname, "descriptions")
    else:
        rctx.file("descriptions/index.json", json.encode({"elements": []}))
    rctx.file("BUILD.bazel", """exports_files(["descriptions/index.json", "needed.json", "sandboxes.json"])\n""")

project_settings = repository_rule(
    implementation = _project_settings_impl,
    doc = "Everything else that is specific to a project, for use by rules.",
    attrs = {
        "descriptions": attr.label(),
        "elements": attr.label(mandatory = True),
        "needed": attr.label(),
        "rust_compiler": attr.string(),
        "rust_compiler_parts": attr.string_list(),
        "single_build_platform": attr.string(),
        "whole": attr.string_list(),
    },
)

_project = tag_class(
    doc = "The project. It is either in a directory, or gets downloaded.",
    attrs = {
        "descriptions": attr.label(doc = "The file index.json that update-descriptions wrote. Elements in there get converted without building others as a whole."),
        "directory": attr.label(doc = "A file next to project.conf, such as //:MODULE.bazel."),
        "elements": attr.label(doc = "The output of resolve.py, if not to load the project as part of the build."),
        "jobs": attr.int(default = 4, doc = "The number of jobs of elements that can't use the jobserver of a worker."),
        "needed": attr.label(doc = "The output of update-needed. This only makes builds faster."),
        "options": attr.string_dict(doc = "Options of the project."),
        "rust_compiler": attr.string(doc = "The element that has the Rust compiler."),
        "rust_compiler_parts": attr.string_list(doc = "Elements that it needs to run, without directories or .bst."),
        "sha256": attr.string(),
        "single_build_platform": attr.label(doc = "The value of --platforms and --host_platform. With this, a single build both converts elements and builds them as a target per library and program, without building any as a whole. Only Bonanza can do that, as BUILD files then come from actions. This takes the place of descriptions."),
        "strip_prefix": attr.string(),
        "targets": attr.string_list(doc = "Elements to build, including what these need. The default is what BuildStream builds."),
        "urls": attr.string_list(),
    },
)

_element = tag_class(
    doc = "Changes of how to build an element.",
    attrs = {
        "command_changes": attr.string_dict(doc = "Regular expressions, and what to replace what matches by. Each has to match a single command."),
        "jobs": attr.int(doc = "The number of jobs, instead of that of the project."),
        "name": attr.string(mandatory = True),
        "whole": attr.bool(doc = "Whether not to try to convert it before it gets built, as it uses what it builds. This only saves time."),
    },
)

def _bst_impl(mctx):
    modules = [module for module in mctx.modules if module.tags.project]
    modules = [module for module in modules if module.is_root] or modules
    projects = [project for module in modules for project in module.tags.project]
    if len(projects) != 1:
        fail("There are {} projects, instead of one".format(len(projects)))
    project = projects[0]
    changes = modules[0].tags.element
    buildstream(name = "bst_buildstream")
    project_files(
        name = "bst_project",
        directory = project.directory,
        sha256 = project.sha256,
        strip_prefix = project.strip_prefix,
        urls = project.urls,
    )
    loaded_elements(
        name = "bst_elements",
        elements = project.elements,
        jobs = project.jobs,
        project = "@bst_project//:BUILD.bazel",
        settings = json.encode({
            "command-changes": {element.name: element.command_changes for element in changes if element.command_changes},
            "jobs": {element.name: element.jobs for element in changes if element.jobs},
            "options": project.options,
            "targets": project.targets,
        }),
    )
    project_settings(
        name = "bst_settings",
        descriptions = project.descriptions,
        elements = "@bst_elements//:elements.json",
        needed = project.needed,
        rust_compiler = project.rust_compiler,
        rust_compiler_parts = project.rust_compiler_parts,
        single_build_platform = str(project.single_build_platform) if project.single_build_platform else "",
        whole = [element.name for element in changes if element.whole],
    )

bst = module_extension(
    implementation = _bst_impl,
    tag_classes = {
        "element": _element,
        "project": _project,
    },
)
