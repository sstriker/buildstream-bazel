"""Asks the build system of an element what it would build."""

load("@bonanza_freedesktop_sdk//:python.bzl", "rootfs_python")
load("@bonanza_freedesktop_sdk//:repositories.bzl", "action_environment", "artifact_path")
load("@bonanza_freedesktop_sdk//:stages.bzl", "SDK_COPTS", "STAGES_WITHOUT_LIBC", "is_toolchain", "stage_of")
load(":names.bzl", "repository_name")
load(":narrowed_sources.bzl", "complete_name", "narrowed_name")

# How often dry_run.py can ask for more of the code of an element. After that it gets all.
_ATTEMPTS = 3

def source_converter(name, element):
    """Returns the name of the converter for an element's build system, or None.

    Elements for which there is none get converted based on a recording. The same
    goes for those that their converter refuses.

    Args:
      name: The name of the element.
      element: The element, in the format of resolve.py.
    """
    if element.get("type") != "build":
        return None

    if element["kind"] in ["cmake", "meson", "pyproject"]:
        return element["kind"]

    # Those of kind manual and make run Cargo as well, if they have crates.
    if element["kind"] in ["cargo", "make", "manual"] and [s for s in element["sources"] if s["kind"] == "cargo2"]:
        return "cargo"

    # These can't tell what they would do. Compilers mostly use what they build themselves.
    if element["kind"] in ["autotools", "make", "makemaker", "manual", "modulebuild"] and not is_toolchain(name, []):
        return "make"
    return None

def attempts(converter):
    """Returns how many introspected_element() repositories there are for an element."""
    return _ATTEMPTS if converter == "make" else 1

def introspected_name(repository, attempt = 0):
    """Returns the name of an introspected_element(), given that of the bst_element()."""
    return "introspected{}_{}".format(attempt or "", repository.removeprefix("bst_"))

def kept_name(repository, attempt):
    """Returns the name of the kept_sources() that an attempt uses."""
    return "kept{}_{}".format(attempt, repository.removeprefix("bst_"))

def introspection_path(rctx, prefix, repository, count):
    """Returns the directory that the last attempt to introspect an element wrote."""
    for attempt in range(count):
        # The repository gets evaluated at this point.
        introspected = Label("@@{}{}//:BUILD.bazel".format(prefix, introspected_name(repository, attempt)))
        directory = rctx.path(introspected).dirname.get_child("introspection")
        if not directory.get_child("needed_sources.json").exists:
            break
    return directory

def profiled_name(repository):
    """Returns the name of the introspected_element() with a profile, given that of the bst_element()."""
    return "profiled_{}".format(repository.removeprefix("bst_"))

def interface_name(repository):
    """Returns the name of the element_interface(), given that of the bst_element()."""
    return "interface_" + repository.removeprefix("bst_")

def has_interface(name, element):
    """Whether the converter of an element can tell what it installs."""
    return source_converter(name, element) in ["cmake", "make", "meson", "pyproject"]

def is_for_builds(name, element):
    """Whether a partially_built_element() gets the interface of an element.

    It is only for these that needed.json of the project tells whether that suffices.
    """
    return source_converter(name, element) in ["cmake", "meson", "pyproject"]

def interface_paths(rctx, prefix, names):
    """Returns the paths of the interfaces of elements, by name, for those that have one."""
    result = {}
    for name in names:
        repository = Label("@@{}{}//:BUILD.bazel".format(prefix, interface_name(repository_name(name))))
        interface = rctx.path(repository).dirname.get_child("interface")
        if interface.exists:
            result[name] = str(interface.realpath)
    return result

def _element_interface_impl(rctx):
    prefix = rctx.name.removesuffix(interface_name(rctx.attr.repository))
    interface = introspection_path(rctx, prefix, rctx.attr.repository, rctx.attr.attempts).get_child("interface")
    if interface.exists:
        rctx.symlink(interface, "interface")
    rctx.file("BUILD.bazel", """exports_files(["interface"], visibility = ["//visibility:public"])\n""" if interface.exists else "")

element_interface = repository_rule(
    implementation = _element_interface_impl,
    doc = """What an element installs, with placeholders for what needs to be built.

It is empty if the converter doesn't know. Like with artifact(), elements that use this
one don't depend on anything else that its introspected_element() has.""",
    attrs = {
        "attempts": attr.int(default = 1, doc = "How many introspected_element() repositories there are."),
        "repository": attr.string(mandatory = True, doc = "Name of the bst_element()."),
    },
)

# Copies the listed files of one directory to another.
_COPY = """\
import json, os, shutil, sys
source, destination, *lists = sys.argv[1:]
for path in lists:
    with open(path, encoding="utf-8") as f:
        for name in json.load(f):
            target = os.path.join(destination, name)
            os.makedirs(os.path.dirname(target), exist_ok=True)
            shutil.copyfile(os.path.join(source, name), target)
"""

def _kept_sources_impl(rctx):
    def directory(name):
        return rctx.path(Label("@@{}{}//:BUILD.bazel".format(prefix, name(rctx.attr.repository)))).dirname

    prefix = rctx.name.removesuffix(kept_name(rctx.attr.repository, rctx.attr.attempt))
    introspected = directory(lambda repository: introspected_name(repository, rctx.attr.attempt - 1))
    python = rootfs_python(rctx.path(rctx.attr._enter))
    result = rctx.execute(
        python.command + [
            "-c",
            _COPY,
            str(directory(complete_name)) + "/narrowed/tree",
            str(rctx.path(".")) + "/kept",
            str(introspected) + "/introspection/kept.json",
            str(introspected) + "/introspection/needed_sources.json",
        ],
        environment = python.environment,
    )
    if result.return_code != 0:
        fail("Failed to copy sources of {}:\n{}".format(rctx.name, result.stderr[-4000:]))
    rctx.file("BUILD.bazel", "")

kept_sources = repository_rule(
    implementation = _kept_sources_impl,
    doc = """Code that an attempt to introspect an element found out to need, in the directory kept.

Commands depend on all files of each repository that a rule uses. So this gets evaluated for
each edit of the element, but attempts that use it only if one of these files changes.""",
    attrs = {
        "attempt": attr.int(mandatory = True, doc = "The attempt that uses it."),
        "repository": attr.string(mandatory = True, doc = "Name of the bst_element()."),
        "_enter": attr.label(default = "@ubuntu_rootfs//:enter.sh"),
    },
)

def _introspected_element_impl(rctx):
    element = json.decode(rctx.attr.element)
    rootfs = rctx.path(rctx.attr._enter)
    python = rootfs_python(rootfs)
    here = str(rctx.path("."))
    attempt = rctx.attr.attempt
    name = profiled_name(rctx.attr.repository) if rctx.attr.profile else introspected_name(rctx.attr.repository, attempt)
    prefix = rctx.name.removesuffix(name)

    def directory(name):
        return rctx.path(Label("@@{}{}//:BUILD.bazel".format(prefix, name))).dirname

    options = {
        "element": element,
        "package_path": "external/{}{}".format(prefix, rctx.attr.repository),
        "repositories": {
            name: repository_name(name)
            for name in rctx.attr.dependencies
            if not is_toolchain(name, ["/include/"])
        },
    }
    is_dry_run = rctx.attr.attempts > 1
    if is_dry_run:
        options |= {
            "profile": rctx.attr.profile,
            "kept": str(directory(kept_name(rctx.attr.repository, attempt))) + "/kept" if attempt else "",
            "repository": rctx.attr.repository,
            "toolchain_copts": SDK_COPTS,
            "without_libc": stage_of(element) in STAGES_WITHOUT_LIBC,
        }

    # Elements that use this one, or are used by it, have the same prefix.
    interfaces = interface_paths(rctx, prefix, rctx.attr.interfaces)
    built = {}
    if attempt:
        previous = directory(introspected_name(rctx.attr.repository, attempt - 1))
        built = {name: None for name in json.decode(rctx.read(previous.get_child("built.json")))}

    # Interfaces suffice for most elements. If one doesn't, this gets its
    # artifact, which builds it. Each attempt can find more of these.
    names = {name: None for _, names in element["layout"] for name in names}

    # Some projects read their own code while they build. These get all of it.
    has_code = rctx.attr.profile
    for _ in range(len(interfaces) + 2):
        rctx.file("options.json", json.encode(options))
        sources = directory((complete_name if has_code else narrowed_name)(rctx.attr.repository))
        _introspect(rctx, python, sources, rootfs, here, action_environment(element), {
            name: (None if name in built else interfaces.get(name)) or artifact_path(rctx, Label(rctx.attr.dependencies[name]))
            for name in names
        })
        needed = rctx.path("introspection/needed.json")
        if needed.exists:
            built |= {name: None for name in json.decode(rctx.read(needed))}
        if rctx.path("introspection/needed_sources.json").exists:
            if attempt < rctx.attr.attempts - 1:
                break
            has_code = True
            options["kept"] = ""
        elif needed.exists:
            pass
        elif not has_code and _may_need_code(rctx):
            has_code = True
            if is_dry_run:
                options["kept"] = ""
        else:
            break
        rctx.delete("introspection")
    rctx.delete("options.json")
    if is_dry_run:
        rctx.file("built.json", json.encode(sorted(built)))
    if rctx.attr.profile:
        # Nothing but this file differs from what the others provide.
        if not rctx.path("introspection/profile.json").exists:
            fail("There is no profile of {}, as it can't be converted".format(rctx.attr.repository))
        rctx.symlink("introspection/profile.json", "profile.json")
    rctx.file("BUILD.bazel", """exports_files(["profile.json"], visibility = ["//visibility:public"])\n""" if rctx.attr.profile else "")

def _may_need_code(rctx):
    """Whether having all code could solve that an element failed to be converted."""
    failure = rctx.path("introspection/failure.json")
    return failure.exists and json.decode(rctx.read(failure))["code"] != "compiled-code-used"

def _introspect(rctx, python, sources, rootfs, here, environment, artifacts):
    result = rctx.execute(
        python.command + [
            rctx.path(rctx.attr.script),
            rctx.path(rctx.attr.converter),
            "options.json",
            str(sources) + "/narrowed",
            str(rootfs.dirname),
            here + "/introspection",
        ] + [
            "{}={}".format(name, path)
            for name, path in artifacts.items()
        ],
        environment = python.environment | environment | {
            "PYTHONPATH": str(rctx.path(rctx.attr.script).dirname),
        },
        timeout = 3600,
    )
    if result.return_code != 0:
        fail("Failed to convert {}:\n{}".format(rctx.name, result.stderr[-4000:]))
    rctx.delete("stage")

introspected_element = repository_rule(
    implementation = _introspected_element_impl,
    doc = """What the converter for the build system of an element writes, in the directory introspection.

The format is that of introspect.py. This only uses the narrowed_sources() of the
element, unless the converter fails with these, and the interfaces of its
dependencies, or artifacts of those for which these don't suffice.

If the converter is dry_run.py, it can tell which code it needs in addition. The
next attempt gets that as kept_sources(). See introspection_path().""",
    attrs = {
        "attempt": attr.int(doc = "How many others precede this one."),
        "attempts": attr.int(default = 1, doc = "How many of these there are for the element."),
        "converter": attr.label(mandatory = True, doc = "The converter, such as convert-element-cargo."),
        "dependencies": attr.string_dict(mandatory = True, doc = "BUILD files of the artifact() of each element in the sandbox."),
        "element": attr.string(mandatory = True, doc = "The element, in the format of resolve.py."),
        "interfaces": attr.string_list(doc = "Names of those that may have an element_interface()."),
        "profile": attr.bool(doc = "Whether to only write what commands spend their time on. This is with all code, so all tools run."),
        "repository": attr.string(mandatory = True, doc = "Name of the bst_element()."),
        "script": attr.label(mandatory = True, doc = "Either introspect.py or dry_run.py, in a repository with what it uses."),
        "_enter": attr.label(default = "@ubuntu_rootfs//:enter.sh"),
    },
)
