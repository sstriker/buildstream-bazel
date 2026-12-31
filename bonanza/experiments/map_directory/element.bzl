"""Converts the build of a project as an action, and runs what it consists of as other actions."""

load("@rules_cc//cc:find_cc_toolchain.bzl", "find_cc_toolchain", "use_cc_toolchain")
load("@rules_cc//cc/common:cc_common.bzl", "cc_common")
load("@rules_cc//cc/common:cc_info.bzl", "CcInfo")

ElementInfo = provider(
    doc = "What others can use of an element.",
    fields = {
        "interface": "Directory with headers, and placeholders of libraries. Conversions use it.",
        "libraries": "Directory with the actual libraries. Only linking uses it.",
        "programs": "Directory with the actual programs. Conversions that run these use it.",
    },
)

BuildSettingInfo = provider(doc = "The value of a flag.", fields = ["value"])

groups_flag = rule(
    implementation = lambda ctx: BuildSettingInfo(value = ctx.build_setting_value),
    build_setting = config.int(flag = True),
    doc = "In how many groups to compile an element. With 0, this uses map_directory() instead.",
)

def _children(expanded):
    """Returns the files of a directory by their path in it."""
    start = len(expanded.directory.path) + 1
    return {file.path[start:]: file for file in expanded.children}

def _run_units(template_ctx, input_directories, output_directories, additional_inputs, tools, additional_params):
    """Creates an action for each thing to compile or link.

    This can only see the names of files. So these are what conversions describe the
    graph with: units has the directories compile/ID, libraries/NAME and programs/NAME,
    each with a file recipe.json, and empty files needs/PATH and objects/ID."""
    files = {}
    for directory, expanded in input_directories.items():
        if directory != "units":
            files |= {"{}/{}".format(directory, path): file for path, file in _children(expanded).items()}
    units = {}
    for path, file in _children(input_directories["units"]).items():
        kind, name, rest = path.split("/", 2)
        unit = units.setdefault((kind, name), struct(recipe = [], needs = [], objects = []))
        if rest == "recipe.json":
            unit.recipe.append(file)
        elif rest.startswith("needs/"):
            unit.needs.append(rest.removeprefix("needs/"))
        else:
            unit.objects.append(rest.removeprefix("objects/"))

    def run(unit, output, inputs, what):
        args = template_ctx.args()
        args.add_all(["compile" if what == "Compiling" else "link", additional_params["compiler"], unit.recipe[0], output])
        for name, file in inputs.items():
            args.add_all([name, file])
        template_ctx.run(
            outputs = [output],
            inputs = unit.recipe + inputs.values(),
            executable = tools["script"],
            tools = [tools["toolchain"]],
            arguments = [args],
            progress_message = "{} {} of {}".format(what, output.basename, additional_params["name"]),
        )

    objects = {}
    for (kind, name), unit in units.items():
        if kind == "compile":
            objects[name] = template_ctx.declare_file(name + ".o", directory = output_directories["objects"])
            run(unit, objects[name], {path: files[path] for path in unit.needs}, "Compiling")
    for (kind, name), unit in units.items():
        if kind != "compile":
            run(
                unit,
                template_ctx.declare_file(name, directory = output_directories[kind]),
                {"objects/" + o: objects[o] for o in unit.objects} | {path: files[path] for path in unit.needs},
                "Linking",
            )

def _run_groups(directory, run, count, units, sources, generated, libraries_of, toolchain):
    """Does the same as _run_units() with a fixed number of actions, for any version of Bazel.

    What there is to compile gets divided over groups by the hash of its name. Each group has
    a directory with everything that it needs, so only repeats after an edit of that."""
    groups = [directory("group_{}".format(i)) for i in range(count)]
    run("Distribute", "distribute", [units, sources, generated], groups, [units.path, sources.path, generated.path])
    compiler = toolchain.compiler_executable
    objects = [directory("objects_{}".format(i)) for i in range(count)]
    for group, output in zip(groups, objects):
        run("CompileGroup", "compile_group", depset([group], transitive = [toolchain.all_files]), [output], [compiler, group.path])
    programs, libraries = directory("programs"), directory("libraries")
    run(
        "LinkAll",
        "link_all",
        depset([units] + objects + libraries_of.values(), transitive = [toolchain.all_files]),
        [programs, libraries],
        [compiler, units.path, json.encode({n: d.path for n, d in libraries_of.items()})] + [o.path for o in objects],
    )
    return programs, libraries

def _element_impl(ctx):
    name = ctx.label.name

    def directory(kind):
        return ctx.actions.declare_directory("{}.{}".format(name, kind))

    def run(mnemonic, command, inputs, outputs, arguments):
        ctx.actions.run(
            mnemonic = mnemonic,
            executable = ctx.file._script,
            arguments = [command] + [o.path for o in outputs] + arguments,
            inputs = depset(
                ctx.files._runtime + (inputs if type(inputs) == "list" else []),
                transitive = [] if type(inputs) == "list" else [inputs],
            ),
            outputs = outputs,
            progress_message = "{} of {}".format(mnemonic, name),
        )

    prefix = ctx.label.package + "/" if ctx.label.package else ""
    if ctx.label.workspace_root:
        prefix = "{}/{}".format(ctx.label.workspace_root, prefix)

    # What conversions use of the sources is less than all of them, so that they don't
    # run again after most edits.
    sources, narrowed, for_configure = directory("sources"), directory("narrowed"), directory("for_configure")
    run("Narrow", "narrow", ctx.files.srcs, [sources, narrowed, for_configure], [
        json.encode({"kept": ctx.attr.kept, "configure": [f.path[len(prefix):] for f in ctx.files.configure_srcs]}),
        prefix,
    ] + [f.path for f in ctx.files.srcs])

    interfaces = {d.label.name: d[ElementInfo].interface for d in ctx.attr.deps}
    programs = [t[ElementInfo].programs for t in ctx.attr.tools]
    common = [json.encode({
        "interfaces": {n: d.path for n, d in interfaces.items()},
        "programs": [p.path for p in programs],
        "command": ctx.attr.configure,
        "build": ctx.attr.build,
        "stand_in": ctx.file._stand_in.path,
    })]
    configured = directory("configured")
    run("Configure", "configure", [for_configure] + programs + interfaces.values(), [configured], common + [for_configure.path])

    units, generated, interface = directory("units"), directory("generated"), directory("interface")
    run(
        "Convert",
        "convert",
        [narrowed, configured, ctx.file._stand_in] + programs + interfaces.values(),
        [units, generated, interface],
        common + [narrowed.path, configured.path],
    )

    # The compiler is that of the toolchain which Bazel selects, and not that of the dry run.
    toolchain = find_cc_toolchain(ctx)
    libraries_of = {d.label.name: d[ElementInfo].libraries for d in ctx.attr.deps}
    groups = ctx.attr._groups[BuildSettingInfo].value
    if groups:
        built_programs, libraries = _run_groups(directory, run, groups, units, sources, generated, libraries_of, toolchain)
    else:
        objects, built_programs, libraries = directory("objects"), directory("programs"), directory("libraries")
        ctx.actions.map_directory(
            mnemonic = "RunUnit",
            implementation = _run_units,
            input_directories = {"generated": generated, "sources": sources, "units": units} |
                                {"deps/" + n: d for n, d in libraries_of.items()},
            output_directories = {"libraries": libraries, "objects": objects, "programs": built_programs},
            tools = {"script": ctx.file._script, "toolchain": toolchain.all_files},
            additional_params = {"compiler": toolchain.compiler_executable, "name": name},
        )
    return [
        DefaultInfo(files = depset([built_programs, libraries])),
        ElementInfo(interface = interface, libraries = libraries, programs = built_programs),
    ]

element = rule(
    implementation = _element_impl,
    attrs = {
        "build": attr.string(default = "make", doc = "The command that builds the project."),
        "configure": attr.string(default = "true", doc = "The command that configures it."),
        "configure_srcs": attr.label_list(allow_files = True, doc = "Sources that the command to configure it needs the contents of."),
        "deps": attr.label_list(providers = [ElementInfo], doc = "Elements with libraries that this one links."),
        "kept": attr.string_list(doc = "C sources that the build needs the contents of."),
        "srcs": attr.label_list(allow_files = True),
        "tools": attr.label_list(providers = [ElementInfo], doc = "Elements with programs that the build runs."),
        "_groups": attr.label(default = "//:groups"),
        "_runtime": attr.label(default = "//:runtime", doc = "What the script needs."),
        "_script": attr.label(allow_single_file = True, default = "//:script"),
        "_stand_in": attr.label(allow_single_file = True, default = "//:stand-in"),
    },
    toolchains = use_cc_toolchain(),
)

def _element_library_impl(ctx):
    element = ctx.attr.element[ElementInfo]

    # An action of its own, so that what uses it doesn't depend on other libraries.
    library = ctx.actions.declare_file(ctx.label.name + "/" + ctx.attr.library)
    ctx.actions.run_shell(
        mnemonic = "PickLibrary",
        command = 'cp "$1" "$2"',
        arguments = ["{}/{}".format(element.libraries.path, ctx.attr.library), library.path],
        inputs = [element.libraries],
        outputs = [library],
    )
    toolchain = find_cc_toolchain(ctx)
    features = cc_common.configure_features(ctx = ctx, cc_toolchain = toolchain)
    return [
        DefaultInfo(files = depset([library])),
        CcInfo(linking_context = cc_common.create_linking_context(
            linker_inputs = depset([cc_common.create_linker_input(
                owner = ctx.label,
                libraries = depset([cc_common.create_library_to_link(
                    actions = ctx.actions,
                    cc_toolchain = toolchain,
                    feature_configuration = features,
                    static_library = library,
                )]),
            )]),
        )),
    ]

element_library = rule(
    implementation = _element_library_impl,
    doc = "One library of an element, for rules like cc_binary() to depend on.",
    attrs = {
        "element": attr.label(mandatory = True, providers = [ElementInfo]),
        "library": attr.string(mandatory = True),
    },
    fragments = ["cpp"],
    toolchains = use_cc_toolchain(),
)
