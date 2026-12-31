"""Asks the build system of an element what it would build."""

load("@bonanza_freedesktop_sdk//:python.bzl", "rootfs_python")
load("@bonanza_freedesktop_sdk//:repositories.bzl", "action_environment", "artifact_path", "load_together")
load("@bonanza_freedesktop_sdk//:stages.bzl", "is_built_whole", "is_toolchain")
load("@bst_settings//:settings.bzl", "COMMON_COPTS")
load(":compilers.bzl", "read_compiler")
load(":names.bzl", "repository_name")
load(":narrowed_sources.bzl", "complete_name", "configure_sources_name", "git_name", "narrowed_name")

# The same for configure.py, which can also ask for headers of other elements.
_CONFIGURE_ATTEMPTS = 4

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
    if element["kind"] in ["autotools", "make", "makemaker", "manual", "modulebuild"] and not is_built_whole(name):
        return "make"
    return None

def configure_attempts():
    """Returns how many configured_element() repositories there are for an element that has any."""
    return _CONFIGURE_ATTEMPTS

def attempts(converter):
    """Returns how many introspected_element() repositories there are for an element."""
    return _ATTEMPTS if converter == "make" else 1

def introspected_name(repository, attempt = 0):
    """Returns the name of an introspected_element(), given that of the bst_element()."""
    return "introspected{}_{}".format(attempt or "", repository.removeprefix("bst_"))

def configured_name(repository, attempt = 0):
    """Returns the name of a configured_element(), given that of the bst_element()."""
    return "configured{}_{}".format(attempt or "", repository.removeprefix("bst_"))

def kept_name(repository, attempt, configures = False):
    """Returns the name of the kept_sources() that an attempt uses."""
    return "{}kept{}_{}".format("configure_" if configures else "", attempt, repository.removeprefix("bst_"))

def is_configured_separately(element):
    """Whether an element that dry_run.py converts has a configured_element()."""
    return bool(element.get("configure"))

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

def filtered_name(name, elements):
    """Returns the name of the element that has the files of a filter element, or the same name for others."""
    for _ in elements:
        if elements[name].get("type") != "filter":
            break
        name = elements[name]["layout"][0][1][0]
    return name

def configure_interface_name(repository):
    """Returns the name of the configure_interface(), given that of the bst_element()."""
    return "configure_interface_" + repository.removeprefix("bst_")

def configure_headers_name(repository, attempt):
    """Returns the name of the configure_headers() that an attempt uses."""
    return "configure_headers{}_{}".format(attempt or "", repository.removeprefix("bst_"))

def interface_paths(rctx, prefix, names, repository_of = interface_name):
    """Returns the paths of the interfaces of elements, by name, for those that have one."""
    interfaces = {
        name: rctx.path(Label("@@{}{}//:BUILD.bazel".format(prefix, repository_of(repository_name(name))))).dirname.get_child("interface")
        for name in names
    }
    if len(interfaces) > 1:
        load_together(rctx)
    return {name: str(interface.realpath) for name, interface in interfaces.items() if interface.exists}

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

def _filtered_interface_impl(rctx):
    name = rctx.attr.filtered
    prefix = rctx.name.removesuffix(interface_name(rctx.attr.repository))
    python = rootfs_python(rctx.path(rctx.attr._enter))
    interfaces = interface_paths(rctx, prefix, [name])
    if interfaces:
        rctx.file("element.json", rctx.attr.element)
        result = rctx.execute(
            python.command + [rctx.path(rctx.attr.script), "element.json", repository_name(name), interfaces[name], "interface"],
            environment = python.environment | {"PYTHONPATH": str(rctx.path(rctx.attr.script).dirname)},
        )
        if result.return_code != 0:
            fail("Failed to filter the interface of {}:\n{}".format(name, result.stderr[-4000:]))
        rctx.delete("element.json")
        rctx.delete("stage")
    rctx.file("BUILD.bazel", """exports_files(["interface"], visibility = ["//visibility:public"])\n""" if interfaces else "")

filtered_interface = repository_rule(
    implementation = _filtered_interface_impl,
    doc = """The element_interface() of a filter element: a selection of the files of another interface.

It is empty if the other one is. See filter_interface.py.""",
    attrs = {
        "element": attr.string(mandatory = True, doc = "The filter element, in the format of resolve.py."),
        "filtered": attr.string(mandatory = True, doc = "Name of the element that it filters, such as components/libpng.bst."),
        "repository": attr.string(mandatory = True, doc = "Name of the bst_element() of the filter element."),
        "script": attr.label(mandatory = True, doc = "The script filter_interface.py, in a repository with what it uses."),
        "_enter": attr.label(default = "@ubuntu_rootfs//:enter.sh"),
    },
)

def _run_headers(rctx, *arguments):
    python = rootfs_python(rctx.path(rctx.attr._enter))
    result = rctx.execute(
        python.command + [rctx.path(rctx.attr.script)] + list(arguments),
        environment = python.environment | {"PYTHONPATH": str(rctx.path(rctx.attr.script).dirname)},
    )
    if result.return_code != 0:
        fail("Failed to copy headers for {}:\n{}".format(rctx.name, result.stderr[-4000:]))

def _configure_interface_impl(rctx):
    prefix = rctx.name.removesuffix(configure_interface_name(repository_name(rctx.attr.element_name)))
    for name, path in interface_paths(rctx, prefix, [rctx.attr.element_name]).items():
        _run_headers(rctx, "omit", name, path, str(rctx.path("interface")))
    rctx.file("BUILD.bazel", "")

configure_interface = repository_rule(
    implementation = _configure_interface_impl,
    doc = """The part of an element_interface() that configured_element() uses.

It tells which headers there are, but not what is in them. See headers.py.""",
    attrs = {
        "element_name": attr.string(mandatory = True, doc = "The name of the element."),
        "script": attr.label(mandatory = True, doc = "The script headers.py, in a repository with what it uses."),
        "_enter": attr.label(default = "@ubuntu_rootfs//:enter.sh"),
    },
)

def _configure_headers_impl(rctx):
    attempt = rctx.attr.attempt
    prefix = rctx.name.removesuffix(configure_headers_name(rctx.attr.repository, attempt))

    def directory(name):
        return rctx.path(Label("@@{}{}//:BUILD.bazel".format(prefix, name))).dirname

    previous, needed = "", ""
    if attempt:
        previous = str(directory(configure_headers_name(rctx.attr.repository, attempt - 1))) + "/headers"
        missing = directory(configured_name(rctx.attr.repository, attempt - 1)).get_child("configuration").get_child("needed_headers.json")
        needed = str(missing) if missing.exists else ""
    _run_headers(
        rctx,
        "select",
        str(rctx.path("headers")),
        str(directory(configure_sources_name(rctx.attr.repository))) + "/narrowed/tree",
        previous,
        needed,
        *["{}={}".format(name, path) for name, path in interface_paths(rctx, prefix, rctx.attr.interfaces).items()]
    )
    rctx.file("BUILD.bazel", "")

configure_headers = repository_rule(
    implementation = _configure_headers_impl,
    doc = """Headers of other elements that an attempt to configure an element gets, in the directory headers.

As with kept_sources(), this gets evaluated for each edit of a header, but the
configured_element() only if one of these changes.""",
    attrs = {
        "attempt": attr.int(doc = "The attempt that uses it."),
        "interfaces": attr.string_list(doc = "Names of the elements that may have an element_interface()."),
        "repository": attr.string(mandatory = True, doc = "Name of the bst_element()."),
        "script": attr.label(mandatory = True, doc = "The script headers.py, in a repository with what it uses."),
        "_enter": attr.label(default = "@ubuntu_rootfs//:enter.sh"),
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

    prefix = rctx.name.removesuffix(kept_name(rctx.attr.repository, rctx.attr.attempt, rctx.attr.configures))
    previous_name, output = (configured_name, "configuration") if rctx.attr.configures else (introspected_name, "introspection")
    previous = directory(lambda repository: previous_name(repository, rctx.attr.attempt - 1)).get_child(output)
    python = rootfs_python(rctx.path(rctx.attr._enter))
    result = rctx.execute(
        python.command + [
            "-c",
            _COPY,
            str(directory(complete_name)) + "/narrowed/tree",
            str(rctx.path(".")) + "/kept",
        ] + [
            str(previous.get_child(name))
            for name in ["kept.json", "needed_sources.json"]
            if previous.get_child(name).exists
        ],
        environment = python.environment,
    )
    if result.return_code != 0:
        fail("Failed to copy sources of {}:\n{}".format(rctx.name, result.stderr[-4000:]))
    rctx.file("BUILD.bazel", "")

kept_sources = repository_rule(
    implementation = _kept_sources_impl,
    doc = """Code that an attempt to configure or introspect an element found out to need, in the directory kept.

Commands depend on all files of each repository that a rule uses. So this gets evaluated for
each edit of the element, but attempts that use it only if one of these files changes.""",
    attrs = {
        "attempt": attr.int(mandatory = True, doc = "The attempt that uses it."),
        "configures": attr.bool(doc = "Whether that is a configured_element(), instead of an introspected_element()."),
        "repository": attr.string(mandatory = True, doc = "Name of the bst_element()."),
        "_enter": attr.label(default = "@ubuntu_rootfs//:enter.sh"),
    },
)

def _repositories(compiler, dependencies):
    """Returns the names of repositories that converted targets can refer to, by element."""
    return {name: repository_name(name) for name in dependencies if not is_toolchain(compiler, name, ["/include/"])}

def _artifact_paths(rctx, element, interfaces, built):
    """Returns the paths of what the sandbox has, by element: an interface, unless that doesn't suffice."""
    return {
        name: (None if name in built else interfaces.get(name)) or artifact_path(rctx, Label(rctx.attr.dependencies[name]))
        for name in {name: None for _, names in element["layout"] for name in names}
    }

def _integration(rctx, built):
    """Returns the option of the same name of introspect.py, given what doesn't suffice."""
    if not rctx.attr.integration:
        return None
    return {
        "actual": [name for name in built if name.startswith("integration:")],
        "plan": str(rctx.path(rctx.attr.integration_plan)),
        "tools": str(rctx.path(rctx.attr.integration).dirname),
    }

def _git(rctx, directory, needed):
    """Returns the option of the same name of introspect.py, given what doesn't suffice."""

    def path(kind, name):
        # The repository only gets evaluated if something needs it.
        if not rctx.attr.has_git or "git:" + kind not in needed:
            return ""
        return "{}/narrowed/{}".format(directory(git_name(rctx.attr.repository, kind)), name)

    return {
        "actual": "git:repository" in needed,
        "descriptions": path("description", "descriptions.json"),
        "repositories": path("repository", "repositories"),
        "stand_in": str(rctx.path(rctx.attr.git)),
    }

def _configured_element_impl(rctx):
    element = json.decode(rctx.attr.element)
    rootfs = rctx.path(rctx.attr._enter)
    python = rootfs_python(rootfs)
    attempt = rctx.attr.attempt
    prefix = rctx.name.removesuffix(configured_name(rctx.attr.repository, attempt))
    compiler = read_compiler(rctx, prefix, rctx.attr.repository)

    def directory(name):
        return rctx.path(Label("@@{}{}//:BUILD.bazel".format(prefix, name))).dirname

    built = {}
    if attempt:
        previous = directory(configured_name(rctx.attr.repository, attempt - 1))
        built = {name: None for name in json.decode(rctx.read(previous.get_child("built.json")))}

    # The last attempt has all headers.
    has_headers = attempt == _CONFIGURE_ATTEMPTS - 1
    interfaces = interface_paths(rctx, prefix, rctx.attr.interfaces, interface_name if has_headers else configure_interface_name)
    options = {
        "element": element,
        "headers": "" if has_headers else str(directory(configure_headers_name(rctx.attr.repository, attempt))) + "/headers",
        "kept": str(directory(kept_name(rctx.attr.repository, attempt, configures = True))) + "/kept" if attempt else "",
        "repositories": _repositories(compiler, rctx.attr.dependencies),
    }
    sources = directory(configure_sources_name(rctx.attr.repository))
    for _ in range(len(interfaces) + 4):
        rctx.file("options.json", json.encode(options | {"git": _git(rctx, directory, built), "integration": _integration(rctx, built)}))
        _run_script(rctx, python, sources, rootfs, "configuration", action_environment(element), _artifact_paths(rctx, element, interfaces, built))
        needed = rctx.path("configuration/needed.json")
        if needed.exists:
            built |= {name: None for name in json.decode(rctx.read(needed))}
        if not needed.exists or _needs_contents(rctx.path("configuration")):
            break
        rctx.delete("configuration")
    rctx.delete("options.json")
    rctx.file("built.json", json.encode(sorted(built)))
    rctx.file("BUILD.bazel", "")

configured_element = repository_rule(
    implementation = _configured_element_impl,
    doc = """What the commands that configure an element write, in the directory configuration.

The format is that of configure.py. This is apart from introspected_element(), as it
takes most of the time, while it only uses few of the sources. If it turns out to need
more of these, the next attempt gets them as kept_sources(). The same goes for headers
of other elements, by way of configure_headers().""",
    attrs = {
        "attempt": attr.int(doc = "How many others precede this one."),
        "converter": attr.label(mandatory = True, doc = "The program build-tracer."),
        "dependencies": attr.string_dict(mandatory = True, doc = "BUILD files of the artifact() of each element in the sandbox."),
        "element": attr.string(mandatory = True, doc = "The element, in the format of resolve.py, with only the commands that configure it."),
        "git": attr.label(mandatory = True, doc = "The program git-stand-in."),
        "has_git": attr.bool(doc = "Whether the sources have Git repositories."),
        "integration": attr.label(doc = "BUILD file of the repository with integration-replay, if there are integration commands."),
        "integration_plan": attr.label(doc = "The plan of the integration_plan() for the element, for that."),
        "interfaces": attr.string_list(doc = "Names of those that may have an element_interface()."),
        "repository": attr.string(mandatory = True, doc = "Name of the bst_element()."),
        "script": attr.label(mandatory = True, doc = "The script configure.py, in a repository with what it uses."),
        "_enter": attr.label(default = "@ubuntu_rootfs//:enter.sh"),
    },
)

def _needs_contents(configuration):
    """Whether configure.py turned out to need files that lacked their contents."""
    return configuration.get_child("needed_sources.json").exists or configuration.get_child("needed_headers.json").exists

def _configured(directory, repository):
    """Returns what the last configured_element() of an element wrote, or None if that failed.

    The other result is the names of elements for which it needed the artifact."""
    for attempt in range(_CONFIGURE_ATTEMPTS):
        configured = directory(configured_name(repository, attempt))
        output = configured.get_child("configuration")
        if not _needs_contents(output):
            break
    return (
        output if output.get_child("changes.json").exists else None,
        configured.get_child("built.json"),
    )

def _introspected_element_impl(rctx):
    element = json.decode(rctx.attr.element)
    rootfs = rctx.path(rctx.attr._enter)
    python = rootfs_python(rootfs)
    attempt = rctx.attr.attempt
    name = profiled_name(rctx.attr.repository) if rctx.attr.profile else introspected_name(rctx.attr.repository, attempt)
    prefix = rctx.name.removesuffix(name)
    compiler = read_compiler(rctx, prefix, rctx.attr.repository)

    def directory(name):
        return rctx.path(Label("@@{}{}//:BUILD.bazel".format(prefix, name))).dirname

    options = {
        "element": element,
        "package_path": "external/{}{}".format(prefix, rctx.attr.repository),
        "repositories": _repositories(compiler, rctx.attr.dependencies),
    }
    is_dry_run = rctx.attr.attempts > 1
    if is_dry_run:
        options |= {
            "profile": rctx.attr.profile,
            "kept": str(directory(kept_name(rctx.attr.repository, attempt))) + "/kept" if attempt else "",
            "repository": rctx.attr.repository,
            "toolchain_copts": COMMON_COPTS,
            "without_libc": compiler["without_libc"],
        }

    # Elements that use this one, or are used by it, have the same prefix.
    interfaces = interface_paths(rctx, prefix, rctx.attr.interfaces)
    built = {}
    if attempt:
        previous = directory(introspected_name(rctx.attr.repository, attempt - 1))
        built = {name: None for name in json.decode(rctx.read(previous.get_child("built.json")))}
    if is_dry_run:
        options["configured"] = ""

        # Profiles are about all commands.
        if is_configured_separately(element) and not rctx.attr.profile:
            configured, configured_built = _configured(directory, rctx.attr.repository)
            if configured:
                options["configured"] = str(configured)
                built |= {name: None for name in json.decode(rctx.read(configured_built))}

    # Interfaces suffice for most elements. If one doesn't, this gets its
    # artifact, which builds it. Each attempt can find more of these.

    # Some projects read their own code while they build. These get all of it.
    has_code = rctx.attr.profile
    for _ in range(len(interfaces) + 5):
        rctx.file("options.json", json.encode(options | {"git": _git(rctx, directory, built), "integration": _integration(rctx, built)}))
        sources = directory((complete_name if has_code else narrowed_name)(rctx.attr.repository))
        _run_script(rctx, python, sources, rootfs, "introspection", action_environment(element), _artifact_paths(rctx, element, interfaces, built))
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

def _run_script(rctx, python, sources, rootfs, output, environment, artifacts):
    result = rctx.execute(
        python.command + [
            rctx.path(rctx.attr.script),
            rctx.path(rctx.attr.converter),
            "options.json",
            str(sources) + "/narrowed",
            str(rootfs.dirname),
            str(rctx.path(output)),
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
dependencies, or artifacts of those for which these don't suffice. The same goes
for what integration commands of these create.

If the converter is dry_run.py, it can tell which code it needs in addition. The
next attempt gets that as kept_sources(). See introspection_path(). It continues with
what configured_element() wrote, if there is one that succeeded.""",
    attrs = {
        "attempt": attr.int(doc = "How many others precede this one."),
        "attempts": attr.int(default = 1, doc = "How many of these there are for the element."),
        "converter": attr.label(mandatory = True, doc = "The converter, such as convert-element-cargo."),
        "dependencies": attr.string_dict(mandatory = True, doc = "BUILD files of the artifact() of each element in the sandbox."),
        "element": attr.string(mandatory = True, doc = "The element, in the format of resolve.py."),
        "git": attr.label(mandatory = True, doc = "The program git-stand-in."),
        "has_git": attr.bool(doc = "Whether the sources have Git repositories."),
        "integration": attr.label(doc = "BUILD file of the repository with integration-replay, if there are integration commands."),
        "integration_plan": attr.label(doc = "The plan of the integration_plan() for the element, for that."),
        "interfaces": attr.string_list(doc = "Names of those that may have an element_interface()."),
        "profile": attr.bool(doc = "Whether to only write what commands spend their time on. This is with all code, so all tools run."),
        "repository": attr.string(mandatory = True, doc = "Name of the bst_element()."),
        "script": attr.label(mandatory = True, doc = "Either introspect.py or dry_run.py, in a repository with what it uses."),
        "_enter": attr.label(default = "@ubuntu_rootfs//:enter.sh"),
    },
)
