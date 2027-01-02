"""Elements of a BuildStream project as targets, of which actions do everything.

The rules in bst_element.bzl convert an element in the loading phase. What that runs can't
come from targets, so elements like shells and Python get built as a whole for it. Here,
conversions are actions. These can run what other targets built, so nothing gets built as
a whole. In return, the files that an element consists of are no targets.

See docs/design/conversions-as-actions.md.
"""

load("@bst_settings//:settings.bzl", "SINGLE_BUILD_PLATFORM")

BstElementInfo = provider(
    doc = "What others can use of an element.",
    fields = {
        "artifact": "Directory with all that it installs, in the format of internal/bstbuild/artifact.",
        "attempts": "Outputs of narrow-sources and of all attempts to convert it, or None.",
        "configured": "The same for the attempts to configure it, if it has a separate command for that.",
        "interface": "The same with placeholders for what needs to be built, or None if there is no such thing.",
        "times": "Files in which each attempt tells what took how long.",
        "steps": "What element_tests() uses of a converted_element(), or None.",
    },
)

ElementDescriptionInfo = provider(
    doc = "What the repository of an element has apart from its sources, see described_element().",
    fields = {
        "interface": "Like that of the BstElementInfo, but with labels of targets.",
    },
)

# How often commands can ask for contents of sources that they turn out to need.
_CONFIGURE_ATTEMPTS = 3

# Without needed.json, each attempt only finds the next element that it needs, such as Perl, then
# M4, then a compiler. If none of them suffices, each conversion has to configure the element.
_CONFIGURE_ATTEMPTS_TO_DISCOVER = 8
_CONVERT_ATTEMPTS = 4

# Elements like GCC run many programs, some of which run others in turn. Each of these can
# take another attempt.
_CONVERT_ATTEMPTS_OF_COMPILERS = 12

# These programs create a sandbox of their own. That of Bazel has symlinks instead of the
# inputs, which don't work in there. Bonanza has no use for this.
_EXECUTION_REQUIREMENTS = {"no-sandbox": "1"}

def _prebuilt_element_impl(ctx):
    return [
        DefaultInfo(files = depset([ctx.file.artifact])),
        BstElementInfo(artifact = ctx.file.artifact, attempts = None, configured = [], interface = None, steps = None, times = []),
    ]

prebuilt_element = rule(
    implementation = _prebuilt_element_impl,
    doc = "An element with an artifact() from the loading phase, such as one that imports files.",
    attrs = {"artifact": attr.label(mandatory = True, allow_single_file = True)},
)

def _convert(ctx, tested, described = None):
    """Declares the actions that convert and compile an element.

    Args:
      ctx: That of a rule with _CONVERTED_ATTRS.
      tested: The steps of the BstElementInfo of the element if this is for the tree that its
        tests run in, as opposed to what it installs, or None.
      described: The BstElementInfo of the element if this is for described_element(), or None.

    Returns:
      The BstElementInfo, or a list of providers if this is for described_element().
    """
    name = ctx.label.name
    element = json.decode(ctx.attr.element)
    dependencies = {dependency: target[BstElementInfo] for target, dependency in ctx.attr.deps.items()}
    rootfs = ctx.file._enter.dirname
    if described:
        for target, dependency in ctx.attr.described_deps.items():
            dependencies[dependency] = struct(
                artifact = dependencies[dependency].artifact,
                interface = target[ElementDescriptionInfo].interface,
            )
        tested = described.steps

    # Those that don't have an interface have been built already.
    interfaces = [d.interface for d in dependencies.values() if d.interface]
    prebuilt = [d.artifact for d in dependencies.values() if not d.interface]
    artifacts = [d.artifact for d in dependencies.values()]

    def needed_by(kind):
        """Returns what is in needed.json for a kind of conversion."""
        return ctx.attr.needed if kind in ["convert", "describe", "fallback", "plan"] else [n for n in ctx.attr.needed if n not in ctx.attr.needed_later]

    def directory(kind):
        return ctx.actions.declare_directory("{}/{}".format(name, kind))

    def options(kind, value):
        file = ctx.actions.declare_file("{}/{}.json".format(name, kind))
        ctx.actions.write(file, json.encode(value))
        return file

    def run(mnemonic, program, arguments, inputs, outputs, tools = [], environment = {}):
        ctx.actions.run(
            mnemonic = mnemonic,
            arguments = arguments,
            env = environment,
            executable = program,
            execution_requirements = _EXECUTION_REQUIREMENTS,
            inputs = inputs,
            outputs = outputs,
            progress_message = "{} {}".format(mnemonic, ctx.attr.element_name),
            tools = tools,
        )

    # What conversions use of the sources is less than all of them, so that they don't run
    # again after most edits.
    def narrow(kind, **settings):
        output = directory(kind)
        file = options(kind + "_options", {"element": json.decode(ctx.attr.staging), "list_links": True} | settings)
        program = [p for p in ctx.files._narrow_sources if p.basename == "narrow-sources"][0]
        stand_in = [p for p in ctx.files._narrow_sources if p.basename == "git-stand-in"][0]
        arguments = ["-git-stand-in", stand_in.path]
        for module in ctx.files.source_programs:
            arguments += ["-source-programs", module.dirname]
        run(
            "Narrow",
            program,
            arguments + [file.path, ctx.file.sources.path if ctx.file.sources else "none", rootfs, output.path],
            [file] + _sources(ctx) + ctx.files._rootfs,
            [output],
            tools = ctx.files._narrow_sources + ctx.files.source_programs,
            environment = ctx.attr.environment,
        )
        return output

    if tested:
        complete, narrowed, git = tested.complete, tested.narrowed, tested.git
    else:
        complete = narrow("complete", keep_code = True, list_code = True)
        narrowed = narrow("narrowed", list_code = True, needed = ctx.attr.needed_sources, run_tools = True)
        git = [narrow("git_" + kind, git = kind) for kind in ["description", "repository"]] if ctx.attr.has_git else []

    def inputs_of(programs):
        return programs.attempts + [programs.artifact] if programs and programs.artifact else []

    times = []

    # What the first conversion of two did, for the other to continue. If there are more, each
    # finds out more about the same commands, so none can.
    unfinished = []

    def attempts(kind, count, program, converter, sources, settings, tools, configured = [], plan = [], integration = [], programs = None, always_ends = False, others = [], compiler = None, unless = []):
        """Runs a program until it has what it needs.

        With always_ends, the last attempt has all artifacts, whether it needs them or not.
        If earlier ones didn't suffice, more edits repeat it, but the element does get built.
        The first one gets what others asked for, which are attempts to do the same. None of
        them do anything if those in unless described the element.
        """
        result = []
        earlier = others + (programs.all_attempts if programs and programs.artifact else [])
        for i in range(count):
            has_all = always_ends and ctx.attr.discover and i == count - 1
            needed = [n for n, d in dependencies.items() if d.interface] if has_all else needed_by(kind)
            given = []
            if i or earlier:
                given = [directory("{}_given_{}".format(kind, i))]
                file = options("{}_requests_{}".format(kind, i), {
                    "artifacts": {n: d.artifact.path for n, d in dependencies.items() if d.interface} if ctx.attr.discover else {},
                    "complete": complete.path,
                    "earlier": [e.path for e in earlier],
                    "everything": bool(sources) and i == count - 1,
                    "git_description": git[0].path if git else "",
                    "git_repository": git[1].path if git else "",
                    "previous": [r.path for r in result],
                    "unless": [u.path for u in unless],
                })
                run(
                    "Provide",
                    ctx.file._convert_in_steps,
                    ["provide", file.path, given[0].path],
                    [file, complete] + git + earlier + unless + result + (artifacts if ctx.attr.discover else []),
                    given,
                )
            output = directory("{}_{}".format(kind, i))
            if kind == "programs" and ctx.attr.program_rounds == 1:
                unfinished.append(ctx.actions.declare_file("{}/{}_{}.unfinished".format(name, kind, i)))
                left = unfinished[-1:]
            else:
                left = []
            times.append(ctx.actions.declare_file("{}/{}_{}.times".format(name, kind, i)))
            file = options("{}_inputs_{}".format(kind, i), {
                "compiler": compiler.path if compiler else "",
                "configured": [c.path for c in configured],
                "converter": converter.path if converter else "",
                "dependencies": {
                    n: {
                        "artifact": d.artifact.path if not d.interface or n in needed else "",
                        "interface": d.interface.path if d.interface else "",
                    }
                    for n, d in dependencies.items()
                },
                "discover": ctx.attr.discover,
                "git_stand_in": ctx.file._git.path,
                "given": given[0].path if given else "",
                "integration_plan": [p.path for p in plan],
                "integration_tools": integration[0].dirname if integration else "",
                "known": needed,
                "options": settings,
                "previous": [r.path for r in result],
                "program": program.path,
                "programs": programs and {
                    "artifact": programs.artifact.path if programs.artifact else "",
                    "asks": kind not in ["convert", "describe"],
                    "attempts": [a.path for a in programs.attempts],
                    "unfinished": [f.path for f in unfinished] if not left else [],
                },
                "rootfs": rootfs,
                "sources": sources.path if sources else "",
                "times": times[-1].path,
                "unfinished": left[0].path if left else "",
                "unless": [u.path for u in unless],
            })
            run(
                kind.capitalize(),
                ctx.file._convert_in_steps,
                ["attempt", file.path, output.path],
                [file] + ([sources] if sources else []) + given + result + unless + configured + plan + ([compiler] if compiler else []) + inputs_of(programs) + (unfinished if not left else []) + interfaces + (artifacts if has_all else prebuilt + [dependencies[n].artifact for n in needed if n in dependencies]) + ctx.files._rootfs,
                [output, times[-1]] + left,
                tools = [program, ctx.file._git] + tools + integration,
                environment = ctx.attr.environment,
            )
            result.append(output)
        return result

    integration = {}
    if ctx.attr.integrates:
        integration = {
            "integration": ctx.files._replay_tools,
            "plan": tested.plan if tested else attempts(
                "plan",
                2 if ctx.attr.discover else 1,
                ctx.file._plan_integration,
                None,
                None,
                {"element": {"layout": element["layout"]}},
                [],
                integration = ctx.files._plan_tools,
            ),
        }
    settings = {"element": element, "repositories": {n: n for n in dependencies}}
    configured = tested.configured if tested else []
    configure_sources = None
    if element.get("configure") and not tested:
        configure_sources = narrow("configure_sources", for_configure = True, needed = ctx.attr.needed_configure_sources)
        configured = attempts(
            "configure",
            _CONFIGURE_ATTEMPTS_TO_DISCOVER if ctx.attr.discover else _CONFIGURE_ATTEMPTS,
            [f for f in ctx.files._configure_tools if f.basename == "configure-element"][0],
            [f for f in ctx.files._configure_tools if f.basename == "build-tracer"][0],
            configure_sources,
            # An edit of other commands doesn't repeat it.
            settings | {"element": element | {"commands": element["commands"][:element["configure"]]}},
            ctx.files._configure_tools,
            **integration
        )

    def convert(kind, programs, tests = False, unless = []):
        return attempts(
            kind,
            _CONVERT_ATTEMPTS_OF_COMPILERS if ctx.attr.runs_programs else _CONVERT_ATTEMPTS,
            ctx.file._dry_run,
            [f for f in ctx.files._convert_tools if f.basename == "compiler-stand-in"][0],
            narrowed,
            settings | {"tests": tests, "units": True},
            ctx.files._convert_tools,
            configured,
            programs = programs,
            always_ends = True,
            unless = unless,
            **integration
        )

    def compiler_of(kind, names):
        """Returns the sandbox of actions that use a compiler, which consists of the elements with the given names."""
        file = options(kind, {
            "artifacts": {n: dependencies[n].artifact.path for n in names},
            "environment": {},
            "layout": [[location, [n for n in staged if n in names]] for location, staged in element["layout"]],
        })
        return struct(inputs = [dependencies[n].artifact for n in names] + [file] + ctx.files._rootfs, names = names, sandbox = file)

    if described:
        compiler = directory("compiler")
        tools = {t.basename: t for t in ctx.files._inspect_tools}
        file = options("compiler_options", {
            "artifacts": {
                n: (d.artifact if n in ctx.attr.compiler or not d.interface else d.interface).path
                for n, d in dependencies.items()
            },
            "element": json.decode(ctx.attr.inspected),
            "program": tools["inspect-compiler"].path,
            "rootfs": rootfs,
            "sources": "none",
            "tracer": tools["build-tracer"].path,
        })
        run(
            "Inspect",
            ctx.file._convert_in_steps,
            ["combine", file.path, compiler.path],
            [file] + interfaces + [dependencies[n].artifact for n in ctx.attr.compiler] + prebuilt + ctx.files._rootfs,
            [compiler],
            tools = ctx.files._inspect_tools,
            environment = ctx.attr.environment,
        )

        # There are rules for what generates code. That doesn't run without its input.
        of_build_system = ctx.file.converter
        narrowed = narrow("description_sources", digest = True, list_code = not of_build_system)
        converted = attempts(
            "describe",
            _CONVERT_ATTEMPTS,
            ctx.file._introspect if of_build_system else ctx.file._dry_run,
            of_build_system or [f for f in ctx.files._describe_tools if f.basename == "compiler-stand-in"][0],
            narrowed,
            {"element": element} | json.decode(ctx.attr.repository),
            [of_build_system] if of_build_system else ctx.files._describe_tools,
            [] if of_build_system else configured,
            always_ends = True,
            others = [] if of_build_system else tested.converted,
            compiler = compiler,
            **integration
        )

        # The converter knows what to build without running Ninja. That only has to happen if it
        # refuses the element, or doesn't know what that installs.
        described_sources, narrowed = narrowed, tested.narrowed
        fallback = convert("fallback", None, unless = converted) if of_build_system else []
        output, interface = directory("description"), directory("interface")
        file = options("description_options", {
            "attempts": [c.path for c in converted],
            "compiler": compiler.path,
            "element": json.decode(ctx.attr.made_from),
            "fallback": [f.path for f in fallback],
            "narrowed": described_sources.path,
            "interface": "" if fallback else described.interface.path,
            "interface_output": interface.path,
        })
        run(
            "Description",
            ctx.file._convert_in_steps,
            ["describe", file.path, output.path],
            [file, compiler, described_sources] + converted + (fallback or [described.interface]),
            [output, interface],
        )
        return [DefaultInfo(files = depset([output])), ElementDescriptionInfo(interface = interface)]

    # Headers are in interfaces, unless conversions needed more of an element.
    def has_artifact(kind, name):
        return ctx.attr.discover or name in needed_by(kind) or not dependencies[name].interface

    def compile_crates(prefix, compiler, common, libraries, objects, inputs):
        """Compiles crates, and returns what each group of each round wrote."""
        rounds = []
        for number in range(ctx.attr.crate_rounds):
            kind = "{}crates_{}_".format(prefix, number)
            groups = [directory("{}group_{}".format(kind, i)) for i in range(ctx.attr.groups)]
            file = options(kind + "options", common | {
                "crates": [[r.path for r in results] for results in rounds],
                "libraries": libraries.path,
                "objects": [o.path for o in objects],
                "rounds": ctx.attr.crate_rounds,
            })
            earlier = [r for results in rounds for r in results]
            run("Collect", ctx.file._build_units, ["collect", file.path] + [g.path for g in groups], [file, libraries] + inputs + objects + earlier, groups)
            results = []
            file = options(kind + "compile_options", {"sandbox": compiler.sandbox.path})
            for i, group in enumerate(groups):
                results.append(directory("{}{}".format(kind, i)))
                run(
                    "Crates",
                    ctx.file._build_units,
                    ["crates", file.path, rootfs, group.path, results[-1].path],
                    [file, group] + compiler.inputs,
                    [results[-1]],
                    environment = ctx.attr.environment,
                )
            rounds.append(results)
        return rounds

    def compile(prefix, compiler, converted, programs):
        """Compiles and links what a conversion found, and returns the artifact with that, and the objects."""
        kind = prefix.removesuffix("_") or "convert"
        headers = {n: d.artifact if has_artifact(kind, n) else d.interface for n, d in dependencies.items()}
        compiled = tested.converted if tested else []
        installed, libraries = directory(prefix + "installed"), directory(prefix + "libraries")
        groups = [directory("{}group_{}".format(prefix, i)) for i in range(ctx.attr.groups)]
        own = [programs.artifact] if programs else []
        earlier = (programs.objects if programs else []) + (tested.objects if tested else [])
        common = {
            "attempts": [c.path for c in converted],
            "compiled": [c.path for c in compiled],
            "layout": element["layout"],
            "programs": own[0].path if own else "",
            "sources": complete.path + "/tree",
            "staged": compiler.names,
        }
        used = common | {
            "artifacts": {n: d.path for n, d in headers.items()},
        }
        inputs = [complete] + own + converted + compiled + headers.values()
        file = options(prefix + "distribute_options", used)
        run(
            "Distribute",
            ctx.file._build_units,
            ["distribute", file.path, installed.path] + [g.path for g in groups],
            [file] + inputs,
            [installed] + groups,
        )
        objects = []
        compile_options = options(prefix + "compile_options", {"sandbox": compiler.sandbox.path})
        for i, group in enumerate(groups):
            objects.append(directory("{}objects_{}".format(prefix, i)))
            run(
                "Compile",
                ctx.file._build_units,
                ["compile", compile_options.path, rootfs, group.path, objects[-1].path],
                [compile_options, group] + compiler.inputs,
                [objects[-1]],
                environment = ctx.attr.environment,
            )

        # This has all artifacts as input. Linking only repeats if what it uses of these changes.
        file = options(prefix + "libraries_options", common | {"artifacts": {n: d.artifact.path for n, d in dependencies.items()}})
        run("Libraries", ctx.file._build_units, ["libraries", file.path, libraries.path], [file] + converted + compiled + artifacts, [libraries])
        crates = compile_crates(prefix, compiler, used, libraries, objects, inputs)
        file = options(prefix + "link_options", {
            "attempts": common["attempts"],
            "crates": [[r.path for r in results] for results in crates],
            "earlier": [o.path for o in earlier],
            "installed": installed.path,
            "libraries": libraries.path,
            "objects": [o.path for o in objects],
            "programs": common["programs"],
            "sandbox": compiler.sandbox.path,
        })
        artifact = directory(prefix + "artifact")
        run(
            "Link",
            ctx.file._build_units,
            ["link", file.path, rootfs, artifact.path],
            [file, installed, libraries] + own + earlier + converted + objects + [r for results in crates for r in results] + compiler.inputs,
            [artifact],
            environment = ctx.attr.environment,
        )
        return struct(artifact = artifact, objects = objects)

    compiler = compiler_of("sandbox", ctx.attr.compiler)
    programs = tested.programs if tested else None
    if ctx.attr.runs_programs and not tested:
        # It builds a compiler and uses that. So there is a conversion to get to know what the
        # compiler consists of, and one that can run it.
        for i in range(ctx.attr.program_rounds):
            kind = "more" * i + "programs"
            found = convert(kind, programs or struct(artifact = None, attempts = []))
            built = compile(kind + "_", compiler, found, programs)
            programs = struct(
                all_attempts = (programs.all_attempts if programs else []) + found,
                artifact = built.artifact,
                attempts = found,
                objects = (programs.objects if programs else []) + built.objects,
            )

    if programs:
        # The one that it builds can use others, such as the assembler.
        compiler = compiler_of("own_sandbox", ctx.attr.compiler + ctx.attr.used_by_own_compiler)
    converted = convert("convert", programs, tests = bool(tested))
    interface = None
    if not tested:
        interface = directory("interface")
        run("Interface", ctx.file._convert_in_steps, ["interface", interface.path] + [c.path for c in converted], converted, [interface])
    built = compile("", compiler, converted, programs)
    return BstElementInfo(
        artifact = built.artifact,
        attempts = [narrowed] + (programs.all_attempts if programs else []) + converted,
        configured = [configure_sources] + configured if configure_sources else [],
        interface = interface,
        steps = struct(
            complete = complete,
            configured = configured,
            converted = converted,
            git = git,
            narrowed = narrowed,
            objects = built.objects,
            plan = integration.get("plan"),
            programs = programs,
        ),
        times = times,
    )

def _converted_element_impl(ctx):
    info = _convert(ctx, None)
    return [
        DefaultInfo(files = depset([info.artifact])),
        info,
        OutputGroupInfo(interface = depset([info.interface])),
    ]

def _described_element_impl(ctx):
    return _convert(ctx, None, ctx.attr.element_actions[BstElementInfo])

def _current_description_impl(ctx):
    output = ctx.actions.declare_file(ctx.label.name)
    description = ctx.file.description
    ctx.actions.run(
        mnemonic = "Current",
        arguments = ["compare", output.path, description.path] + [s.path for s in ctx.files.stored],
        executable = ctx.file._convert_in_steps,
        execution_requirements = _EXECUTION_REQUIREMENTS,
        inputs = [description] + ctx.files.stored,
        outputs = [output],
    )
    return [DefaultInfo(files = depset([output]))]

def _described_filter_impl(ctx):
    filtered = ctx.attr.filtered[ElementDescriptionInfo].interface
    interface = ctx.actions.declare_directory(ctx.label.name + "/interface")
    options = ctx.actions.declare_file(ctx.label.name + "/options.json")
    ctx.actions.write(options, json.encode({
        "element": json.decode(ctx.attr.element),
        "interface": filtered.path,
        "program": ctx.file._filter_interface.path,
    }))
    ctx.actions.run(
        mnemonic = "Combine",
        arguments = ["combine", options.path, interface.path],
        executable = ctx.file._convert_in_steps,
        execution_requirements = _EXECUTION_REQUIREMENTS,
        inputs = [options, filtered],
        outputs = [interface],
        tools = [ctx.file._filter_interface],
    )
    return [ElementDescriptionInfo(interface = interface)]

def _element_tests_impl(ctx):
    name = ctx.label.name
    artifact = _convert(ctx, ctx.attr.tested[BstElementInfo].steps).artifact
    artifacts = {n: d[BstElementInfo].artifact for d, n in ctx.attr.deps.items()}
    sandbox = ctx.actions.declare_file(name + "/sandbox_of_tests.json")
    ctx.actions.write(sandbox, json.encode({
        "artifacts": {n: a.short_path for n, a in artifacts.items()},
        "environment": {},
        "layout": json.decode(ctx.attr.element)["layout"],
    }))
    executable = ctx.actions.declare_file(name + ".sh")
    ctx.actions.write(executable, "#!/bin/sh\nexec {} {} {} {}\n".format(
        ctx.file._test_element.short_path,
        sandbox.short_path,
        ctx.file._enter.short_path.rpartition("/")[0],
        artifact.short_path,
    ), is_executable = True)
    return [
        DefaultInfo(
            executable = executable,
            runfiles = ctx.runfiles(files = [artifact, ctx.file._test_element, sandbox] + artifacts.values() + ctx.files._rootfs),
        ),
        testing.ExecutionInfo(requirements = _EXECUTION_REQUIREMENTS),
    ]

def _sources(ctx):
    # Bonanza's ctx.files doesn't have attributes with allow_single_file.
    return [ctx.file.sources] if ctx.file.sources else []

def _tool(repository, **kwargs):
    return attr.label(cfg = "exec", default = repository, **kwargs)

def _combined_element_impl(ctx):
    name = ctx.label.name
    element = json.decode(ctx.attr.element)
    dependencies = {dependency: target[BstElementInfo] for target, dependency in ctx.attr.deps.items()}

    def combine(kind, program, inputs, tools, **settings):
        output = ctx.actions.declare_directory("{}/{}".format(name, kind))
        file = ctx.actions.declare_file("{}/{}_inputs.json".format(name, kind))
        ctx.actions.write(file, json.encode({"element": element, "program": program.path} | settings))
        ctx.actions.run(
            mnemonic = "Combine",
            arguments = ["combine", file.path, output.path],
            env = ctx.attr.environment,
            executable = ctx.file._convert_in_steps,
            execution_requirements = _EXECUTION_REQUIREMENTS,
            inputs = [file] + inputs,
            outputs = [output],
            progress_message = "Combine {} of {}".format(kind, ctx.attr.element_name),
            tools = [program] + tools,
        )
        return output

    artifact = combine(
        "artifact",
        ctx.file._build_image if element["type"] in ["collect_integration", "compose", "flatpak_image"] else ctx.file._build_element,
        _sources(ctx) + [d.artifact for d in dependencies.values()] + ctx.files._rootfs,
        ctx.files.source_programs,
        artifacts = {n: d.artifact.path for n, d in dependencies.items()},
        rootfs = ctx.file._enter.dirname,
        source_programs = [p.dirname for p in ctx.files.source_programs],
        sources = ctx.file.sources.path if ctx.file.sources else "none",
    )
    interface = None
    if element["type"] == "filter":
        filtered = dependencies[element["layout"][0][1][0]].interface
        if filtered:
            interface = combine("interface", ctx.file._filter_interface, [filtered], [], interface = filtered.path)
    return [
        DefaultInfo(files = depset([artifact])),
        BstElementInfo(artifact = artifact, attempts = None, configured = [], interface = interface, steps = None, times = []),
    ]

# What rules for elements have in common.
_ELEMENT_ATTRS = {
    "deps": attr.label_keyed_string_dict(providers = [BstElementInfo], doc = "The elements in its sandbox, with their names."),
    "element": attr.string(mandatory = True, doc = "The element without its sources, in the format of resolve.py."),
    "element_name": attr.string(mandatory = True, doc = "Its name, such as components/libpng.bst."),
    "environment": attr.string_dict(doc = "The action_environment() of the element."),
    "source_programs": attr.label_list(allow_files = True, doc = "Programs that stage kinds of sources."),
    "sources": attr.label(allow_single_file = True, doc = "The directory of the element_sources(), if there are any."),
    "_convert_in_steps": _tool("@converter_tools//:bin/convert-in-steps", allow_single_file = True),
    "_enter": attr.label(default = "@ubuntu_rootfs//:enter.sh", allow_single_file = True),
    "_rootfs": attr.label(default = "@ubuntu_rootfs//:rootfs"),
}

combined_element = rule(
    implementation = _combined_element_impl,
    doc = "An element that combines or selects files of others. If it has commands, these don't compile anything.",
    attrs = _ELEMENT_ATTRS | {
        "_build_element": _tool("@converter_tools//:bin/build-element", allow_single_file = True),
        "_build_image": _tool("@converter_tools//:bin/build-image", allow_single_file = True),
        "_filter_interface": _tool("@converter_tools//:bin/filter-interface", allow_single_file = True),
    },
)

_CONVERTED_ATTRS = (
    _ELEMENT_ATTRS | {
        "compiler": attr.string_list(doc = "Names of the elements in deps that compiling and linking has in its sandbox."),
        "crate_rounds": attr.int(doc = "How often to compile a set of crates that others use, if there are any."),
        "discover": attr.bool(doc = "Whether needed isn't known. Later attempts then get what the first turns out to need, once all of deps are built."),
        "groups": attr.int(default = 8, doc = "The number of actions that compile it."),
        "has_git": attr.bool(doc = "Whether the sources have Git repositories."),
        "program_rounds": attr.int(default = 1, doc = "How many conversions there are to find these programs, if runs_programs is set."),
        "runs_programs": attr.bool(doc = "Whether it runs programs that it builds itself, and that take long to compile."),
        "integrates": attr.bool(doc = "Whether integration commands run in its sandbox."),
        "needed": attr.string_list(doc = "Names of those in deps of which the interface doesn't suffice, and what else is in needed.json."),
        "needed_later": attr.string_list(doc = "The ones of these that only the last conversion needs, so neither configuring the element nor finding the programs that it runs."),
        "needed_configure_sources": attr.string_list(doc = "Names of sources that commands which configure it need the contents of. It takes these another attempt as well."),
        "needed_sources": attr.string_list(doc = "Sources that conversions need the contents of, as names or patterns like src/*.c. It takes them another attempt to ask for one that this lacks."),
        "staging": attr.string(mandatory = True, doc = "The parts of the element about its sources."),
        "used_by_own_compiler": attr.string_list(doc = "Names of other elements in deps that what it compiles with a compiler that it builds has in its sandbox."),
        "_build_units": _tool("@converter_tools//:bin/build-units", allow_single_file = True),
        "_configure_tools": _tool("//:configure_tools"),
        "_convert_tools": _tool("//:convert_tools"),
        "_dry_run": _tool("@converter_tools//:bin/dry-run-element", allow_single_file = True),
        "_git": _tool("@converter_tools//:bin/git-stand-in", allow_single_file = True),
        "_narrow_sources": _tool("//:narrow_tools"),
        "_plan_integration": _tool("@converter_tools//:bin/plan-integration", allow_single_file = True),
        "_plan_tools": _tool("//:plan_tools"),
        "_replay_tools": _tool("//:replay_tools"),
    }
)

converted_element = rule(
    implementation = _converted_element_impl,
    doc = "An element of which the commands run with stand-ins for the compiler. Others then compile and link each file.",
    attrs = _CONVERTED_ATTRS,
)

described_element = rule(
    implementation = _described_element_impl,
    doc = """Converts an element to BUILD files, for update-descriptions to store.

Rules like cc_library() can't come from actions. So the result is for a later build, in
which it's what the repository of the element gets, instead of converting it while loading.
The other attributes are those of the converted_element().""",
    attrs = _CONVERTED_ATTRS | {
        "converter": attr.label(cfg = "exec", allow_single_file = True, doc = "The converter for the build system of the element, if there is one that can tell what it would build. Otherwise there is a dry run."),
        "described_deps": attr.label_keyed_string_dict(providers = [ElementDescriptionInfo], doc = "Those in deps that have such a target as well, with their names."),
        "element_actions": attr.label(mandatory = True, providers = [BstElementInfo], doc = "The converted_element()."),
        "inspected": attr.string(mandatory = True, doc = "What inspect-compiler needs to know about the element, as JSON."),
        "made_from": attr.string(mandatory = True, doc = "The element that stored_description() compares it with, as JSON."),
        "repository": attr.string(mandatory = True, doc = "Options of the conversion about the repository, as JSON."),
        "_describe_tools": _tool("//:describe_tools"),
        "_inspect_tools": _tool("//:inspect_tools"),
        "_introspect": _tool("@converter_tools//:bin/introspect-element", allow_single_file = True),
    },
)

current_description = rule(
    implementation = _current_description_impl,
    doc = """Fails if what an earlier build stored of a described_element() is out of date.

Rules that load it can only check for changes of the element itself. This converts it again if
anything that it depends on changes, such as the converter, or headers of another element.""",
    attrs = {
        "description": attr.label(allow_single_file = True, mandatory = True, doc = "The described_element()."),
        "stored": attr.label_list(allow_files = True, mandatory = True, doc = "What each stored_description() has."),
        "_convert_in_steps": _tool("@converter_tools//:bin/convert-in-steps", allow_single_file = True),
    },
)

described_filter = rule(
    implementation = _described_filter_impl,
    doc = "The interface of a filter element, for a described_element() that depends on it.",
    attrs = {
        "element": attr.string(mandatory = True, doc = "The filter element, in the format of resolve.py."),
        "filtered": attr.label(mandatory = True, providers = [ElementDescriptionInfo], doc = "What it filters."),
        "_convert_in_steps": _tool("@converter_tools//:bin/convert-in-steps", allow_single_file = True),
        "_filter_interface": _tool("@converter_tools//:bin/filter-interface", allow_single_file = True),
    },
)

element_test = rule(
    implementation = _element_tests_impl,
    doc = """Runs all tests of an element, in the tree that it got built in.

This only compiles what the element itself doesn't consist of, such as programs that are just
tests. The other attributes are those of the converted_element().""",
    attrs = _CONVERTED_ATTRS | {
        "tested": attr.label(mandatory = True, providers = [BstElementInfo], doc = "The converted_element()."),
        "_test_element": _tool("@converter_tools//:bin/test-element", allow_single_file = True),
    },
    test = True,
)

def _requested_sources_impl(ctx):
    output = ctx.actions.declare_file(ctx.label.name)
    info = ctx.attr.element[BstElementInfo]
    options = ctx.actions.declare_file(ctx.label.name + ".json")
    ctx.actions.write(options, json.encode({
        "attempts": [a.path for a in info.attempts[1:]],
        "configured": [c.path for c in info.configured],
        "element": ctx.attr.element_name,
        "narrowed": info.attempts[0].path,
        "times": [t.path for t in info.times],
    }))
    ctx.actions.run(
        mnemonic = "Requested",
        arguments = ["needed", options.path],
        executable = ctx.file._convert_in_steps,
        inputs = [options] + info.attempts + info.configured + info.times,
        outputs = [output],
        progress_message = "Requested by {}".format(ctx.attr.element_name),
    )
    return [DefaultInfo(files = depset([output]))]

requested_sources = rule(
    implementation = _requested_sources_impl,
    doc = """Tells which sources the conversion of an element needed. This always fails, see cmd/update-needed.""",
    attrs = {
        "element": attr.label(mandatory = True, providers = [BstElementInfo], doc = "A converted_element()."),
        "element_name": attr.string(mandatory = True, doc = "Its name, such as components/libpng.bst."),
        "_convert_in_steps": _tool("@converter_tools//:bin/convert-in-steps", allow_single_file = True),
    },
)

def _assembled_element_impl(ctx):
    info = ctx.attr.actions[BstElementInfo]
    return [
        DefaultInfo(files = depset([ctx.file.artifact])),
        BstElementInfo(
            artifact = ctx.file.artifact,
            attempts = info.attempts,
            configured = info.configured,
            interface = ctx.attr.description[ElementDescriptionInfo].interface if ctx.attr.description else info.interface,
            steps = info.steps,
            times = info.times,
        ),
    ]

assembled_element = rule(
    implementation = _assembled_element_impl,
    doc = """A converted_element() with the artifact that targets of its BUILD files make up.

If BUILD files come from actions of the same build, other conversions use this one. That way
nothing gets compiled twice.""",
    attrs = {
        "actions": attr.label(mandatory = True, providers = [BstElementInfo], doc = "The converted_element(), which doesn't compile anything for this."),
        "artifact": attr.label(mandatory = True, allow_single_file = True, doc = "The artifact that its bst_element() has."),
        "description": attr.label(providers = [ElementDescriptionInfo], doc = "The described_element(), if that has an interface which takes no dry run."),
    },
)

def _description_for_repository_impl(ctx):
    return [DefaultInfo(files = ctx.attr.description[DefaultInfo].files)]

def _build_settings_impl(_settings, _attr):
    return {
        "//command_line_option:dynamic_mode": "off",
        "//command_line_option:host_platform": SINGLE_BUILD_PLATFORM,
        "//command_line_option:platforms": SINGLE_BUILD_PLATFORM,
    }

# Repositories have no configuration. This gives what they use the same one as the build.
_build_settings = transition(
    implementation = _build_settings_impl,
    inputs = [],
    outputs = ["//command_line_option:" + name for name in ["dynamic_mode", "host_platform", "platforms"]],
)

description_for_repository = rule(
    implementation = _description_for_repository_impl,
    cfg = _build_settings,
    doc = "A described_element() that a stored_description() refers to.",
    attrs = {"description": attr.label(mandatory = True, doc = "The described_element().")},
)

def _action_elements_impl(rctx):
    for name, build_file in rctx.attr.build_files.items():
        rctx.file(name + "/BUILD.bazel", build_file)
    rctx.file("BUILD.bazel", "")

action_elements = repository_rule(
    implementation = _action_elements_impl,
    doc = "A package for each element, in which a target of the same name has its artifact.",
    attrs = {"build_files": attr.string_dict(mandatory = True, doc = "Contents of BUILD files, by package.")},
)

def _call(rule, attributes):
    return "{}(\n{})\n".format(rule, "".join([
        "    {} = {},\n".format(name, json.encode(value) if type(value) == "string" else repr(value))
        for name, value in attributes.items()
        if value
    ]))

def _package(name):
    return name.removesuffix(".bst").replace(":", "/")

def _target(name):
    return "//{}:{}".format(_package(name), _package(name).rpartition("/")[2])

# There are few crates that others need more of in turn. These are part of the last round.
_CRATE_ROUNDS = 8

# Elements of these kinds run commands that dry-run-element understands.
_CONVERTED_KINDS = ["autotools", "cargo", "cmake", "make", "makemaker", "manual", "meson", "modulebuild", "pyproject"]

def prebuilt_elements(elements, order):
    """Returns the names of elements that only have files which others import."""
    result = {}
    for name in order:
        element = elements.get(name)
        if not element or element["type"] not in ["compose", "filter", "import", "stack"]:
            continue
        if not [d for _, names in element["layout"] for d in names if d not in result]:
            result[name] = None
    return result

def compiler_parts(element, compilers, rust_compilers):
    """Returns the names of the elements that the compilers of an element consist of.

    Args:
      element: The element.
      compilers: For each element that provides a compiler, in the order in which these get
        built, the names of all that compiler consists of. An element uses the last one in
        its sandbox.
      rust_compilers: The same for Rust, in addition to the other one, which links crates.

    Returns:
      A list of names, or None if compilers has none at all.
    """
    if not compilers:
        return None
    dependencies = {d: None for _, names in element["layout"] for d in names}

    def last_of(compilers):
        result = []
        for name, parts in compilers.items():
            if name in dependencies:
                result = [p for p in parts if p in dependencies]
        return result

    parts = {p: None for p in last_of(compilers)}
    if _uses_cargo(element):
        parts.update({p: None for p in last_of(rust_compilers)})
    return list(parts)

def has_actions(element):
    """Whether action_build_file() knows what to do for an element, other than a prebuilt one."""
    if element["type"] != "build":
        return element["type"] not in ["bazel", "import"]
    return element["kind"] in _CONVERTED_KINDS

def _uses_cargo(element):
    if element["type"] != "build":
        return False
    return bool([s for s in element["sources"] if s["kind"] in ["cargo", "cargo2"]] or [c for c in element["commands"] if "cargo" in c])

def action_build_file(name, element, assembled, base, artifact, compiler, environment, groups, integrates, modules, needed, needed_later, needed_configure_sources, needed_sources, own_compiler, prebuilt, program_rounds, runs_programs, sources, tests = False, description = None):
    """Returns the BUILD file of an element for action_elements().

    Args:
      name: Its name, such as components/libpng.bst.
      element: The element, in the format of resolve.py.
      assembled: The names of elements that have an assembled_element().
      base: What canonical labels of repositories of the project start with.
      artifact: Label of the BUILD file of its artifact().
      compiler: Names of the elements that its compiler consists of, or None if that isn't known.
      environment: Its action_environment().
      groups: The number of groups to compile it in.
      integrates: Whether integration commands run in its sandbox.
      modules: Names of repositories with programs that stage these.
      needed: Which elements it needs the artifact of, or None if that isn't known.
      needed_later: The ones of these that only the last conversion needs.
      needed_configure_sources: Which sources the commands that configure it need the contents of, as far as that is known.
      needed_sources: Likewise, but for its conversion.
      own_compiler: Names of the elements that a compiler that it provides consists of, if any.
      prebuilt: The names of elements that have a prebuilt_element().
      program_rounds: How many conversions there are to find these, if runs_programs is set.
      runs_programs: Whether it runs large programs that it builds itself.
      sources: Name of the repository with its sources.
      tests: Whether this is for a repository with the tests of elements.
      description: If this is for a repository with descriptions of elements, other attributes of
        the described_element().
    """
    attributes = {"name": _package(name).rpartition("/")[2], "visibility": ["//visibility:public"]}
    rule = "prebuilt_element"
    if name in prebuilt:
        attributes["artifact"] = artifact.replace("//:BUILD.bazel", "//:artifact")
    else:
        rule = "combined_element"
        dependencies = {d: None for _, names in element["layout"] for d in names}
        attributes |= {
            "deps": {_artifact_target(d, assembled): d for d in dependencies},
            "element": json.encode({key: value for key, value in element.items() if key != "sources" or element["type"] != "build"}),
            "element_name": name,
            "environment": environment,
            "source_programs": ["{}{}//:{}".format(base, m, m.replace("_", "-")) for m in modules],
            "sources": "{}{}//:sources".format(base, sources) if element["sources"] else "",
        }
        if element["type"] == "build":
            rule = "converted_element"
            compiler = dependencies.keys() if compiler == None else [d for d in dependencies if d in compiler]
            attributes |= {
                "compiler": compiler,
                "crate_rounds": _CRATE_ROUNDS if _uses_cargo(element) else 0,
                "discover": needed == None,
                "has_git": bool([s for s in element["sources"] if s["kind"] in ["git_module", "git_repo"]]),
                "groups": groups,
                "integrates": integrates,
                "needed": needed or [],
                "needed_later": needed_later,
                "needed_configure_sources": needed_configure_sources,
                "needed_sources": needed_sources,
                "program_rounds": program_rounds,
                "runs_programs": runs_programs,
                "used_by_own_compiler": [d for d in dependencies if d in own_compiler and d not in compiler] if runs_programs else [],
                "staging": json.encode({key: element[key] for key in ["build-root", "sources"]}),
            }
    if tests and rule == "converted_element":
        rule = "element_test"
        attributes |= {
            "deps": {"@action_sdk" + label: d for label, d in attributes["deps"].items()},
            "tested": "@action_sdk" + _target(name),
            "timeout": "eternal",
        }
    elif description:
        rule = "described_element"
        attributes |= {
            "deps": {"@action_sdk" + label: d for label, d in attributes["deps"].items()},
            "converter": description["converter"],
            "described_deps": {_target(d): d for d in description["deps"]},
            "element_actions": "@action_sdk" + _target(name),
            "inspected": description["inspected"],
            "made_from": description["made_from"],
            "repository": description["repository"],
        }
    return """load("@bonanza_rules//:element_actions.bzl", "{}")\n\n{}""".format(rule, _call(rule, attributes))

def action_target(name, assembled = []):
    """Returns the label of an element in @action_sdk, given the names of those with an assembled_element()."""
    return "@action_sdk" + _artifact_target(name, assembled)

def _artifact_target(name, assembled):
    return "//{}:assembled".format(_package(name)) if name in assembled else _target(name)

def converter_label(converter):
    """Returns the label of a converter that described_element() uses, or nothing if that does a dry run."""
    return "" if converter == "make" else "@converter_tools//:bin/convert-element-" + converter

def assembled_build_file(name, artifact, converter):
    """Returns the addition to a BUILD file with a converted_element() for the assembled_element().

    Args:
      name: The name of the element.
      artifact: The label of the artifact that its bst_element() has.
      converter: The source_converter() of the element.
    """
    return """\nload("@bonanza_rules//:element_actions.bzl", "assembled_element")\n\n""" + _call("assembled_element", {
        "name": "assembled",
        "actions": _target(name),
        "artifact": artifact,
        "description": "@described_sdk" + _target(name) if converter_label(converter) else "",
        "visibility": ["//visibility:public"],
    })

def repository_description_build_file(name):
    """Returns the addition to a BUILD file with a described_element() for the description_for_repository()."""
    return """\nload("@bonanza_rules//:element_actions.bzl", "description_for_repository")\n\n""" + _call("description_for_repository", {
        "name": "description",
        "description": _target(name),
        "visibility": ["//visibility:public"],
    })

def filter_description_build_file(name, element, filtered):
    """Returns the BUILD file with the described_filter() of a filter element, given what it filters."""
    return """load("@bonanza_rules//:element_actions.bzl", "described_filter")\n\n""" + _call("described_filter", {
        "name": _package(name).rpartition("/")[2],
        "element": json.encode(element),
        "filtered": _target(filtered),
        "visibility": ["//visibility:public"],
    })

def current_description_build_file(name, stored):
    """Returns the addition to a BUILD file with a described_element() for the current_description()."""
    return """\nload("@bonanza_rules//:element_actions.bzl", "current_description")\n\n""" + _call("current_description", {
        "name": "current",
        "description": _target(name),
        "stored": stored,
    })

def requests_build_file(name):
    """Returns the BUILD file with the requested_sources() of an element that has a converted_element()."""
    attributes = {"name": _package(name).rpartition("/")[2], "element": "@action_sdk" + _target(name), "element_name": name}
    return """load("@bonanza_rules//:element_actions.bzl", "requested_sources")\n\n""" + _call("requested_sources", attributes)
