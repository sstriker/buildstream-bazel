"""Module extensions that declare the projects to convert."""

load("@bonanza_freedesktop_sdk//:repositories.bzl", "action_environment", "artifact", "artifact_name", "built_name", "lock_elements", "source_programs", "sources_name", "target_name")
load("@bonanza_freedesktop_sdk//:stages.bzl", "rust_layout", "stages")
load("@bst_settings//:settings.bzl", "COMMON_COPTS", "RUST_COMPILER", "SINGLE_BUILD_PLATFORM")
load(":authored_sources.bzl", "authored_build_file", "authored_name", "authored_sources")
load(":bst_element.bzl", "bst_element")
load(":cmake_install.bzl", "cmake_install")
load(":cmake_project.bzl", "cmake_project", "cmake_survey", "survey_summary")
load(":compilers.bzl", "compiler_name")
load(":cuda_toolkit.bzl", "cuda_toolkit")
load(":descriptions.bzl", "stored_description")
load(":element_actions.bzl", "action_build_file", "action_elements", "action_target", "assembled_build_file", "compiler_parts", "converter_label", "current_description_build_file", "filter_description_build_file", "has_actions", "prebuilt_elements", "repository_description_build_file", "requests_build_file")
load(":element_compiler.bzl", "element_compiler", "inspected_compiler", "inspected_name")
load(":element_sandbox.bzl", "element_sandbox", "sandbox_name")
load(":integrated_element.bzl", "integrated_element", "integrated_name")
load(":integration_plan.bzl", "integration_plan", "integration_plan_name", "runs_integration")
load(":introspected_element.bzl", "attempts", "configure_attempts", "configure_headers", "configure_headers_name", "configure_interface", "configure_interface_name", "configured_element", "configured_name", "element_interface", "filtered_interface", "filtered_name", "has_interface", "interface_name", "introspected_element", "introspected_name", "is_configured_separately", "kept_name", "kept_sources", "profiled_name", "source_converter")
load(":names.bzl", "repository_name")
load(":narrowed_sources.bzl", "complete_name", "configure_sources_name", "git_name", "narrowed_name", "narrowed_sources")
load(":partially_built_element.bzl", "compared_element", "compared_name", "needed_elements", "partially_built_element")
load(":sdk_rust_toolchain.bzl", "sdk_rust_toolchain")
load(":sdk_toolchain.bzl", "sdk_toolchain", "sdk_toolchains", "toolchain_name")

_ARCHIVE_ATTRS = {
    "name": attr.string(mandatory = True),
    "prefixes": attr.string_dict(
        doc = "Names of install() tags, and the directories to provide them at.",
    ),
    "sha256": attr.string(mandatory = True),
    "strip_prefix": attr.string(),
    "url": attr.string(mandatory = True),
}

_install = tag_class(attrs = _ARCHIVE_ATTRS | {
    "build": attr.bool(default = True),
    "defines": attr.string_list(),
    "destination": attr.string(mandatory = True),
})

_cuda = tag_class(
    doc = "A CUDA toolkit, which projects can have in prefixes like an install().",
    attrs = {
        "components": attr.string_list(mandatory = True),
        "destination": attr.string(mandatory = True),
        "empty_libraries": attr.string_list(),
        "name": attr.string(mandatory = True),
        "sha256": attr.string(mandatory = True),
        "url": attr.string(mandatory = True),
    },
)

_project = tag_class(attrs = _ARCHIVE_ATTRS | {
    "command_srcs": attr.string_list_dict(),
    "convert_flags": attr.string_list(),
    "delete": attr.string_list(),
    "diagnose_defaults": attr.bool(doc = "Whether the survey leaves out convert_flags, as CMake can configure the project without."),
    "extra_archives": attr.string_list_dict(),
    "extra_deps": attr.string_list_dict(),
    "imports_manifest": attr.label(),
    "install_export": attr.bool(default = True),
    "prune_subdirs": attr.string_list(),
    "quote_includes": attr.string_list(),
    "replace_labels": attr.string_dict(),
    "source_subdir": attr.string(),
    "split_packages": attr.bool(default = True),
})

def _build_file(repository):
    # Repos of this extension are not visible to the module that declares it,
    # so form canonical labels.
    return str(Label("@corpus_marker//:BUILD.bazel")).replace("corpus_marker//", repository + "//")

def _prefixes(tag):
    return {
        _build_file(name + "_install"): destination
        for name, destination in tag.prefixes.items()
    }

def _corpus_impl(module_ctx):
    surveys = {}
    for module in module_ctx.modules:
        for tag in module.tags.cuda:
            cuda_toolkit(
                name = tag.name + "_install",
                components = tag.components,
                empty_libraries = tag.empty_libraries,
                sha256 = tag.sha256,
                url = tag.url,
            )
        for tag in module.tags.install:
            cmake_install(
                name = tag.name + "_install",
                build = tag.build,
                defines = tag.defines,
                destination = tag.destination,
                prefixes = _prefixes(tag),
                sha256 = tag.sha256,
                strip_prefix = tag.strip_prefix,
                url = tag.url,
            )
        for tag in module.tags.project:
            attributes = dict(
                command_srcs = tag.command_srcs,
                convert_flags = tag.convert_flags,
                delete = tag.delete,
                element = tag.name,
                extra_archives = tag.extra_archives,
                extra_deps = tag.extra_deps,
                imports_manifest = tag.imports_manifest,
                install_export = tag.install_export,
                prefixes = _prefixes(tag),
                prune_subdirs = tag.prune_subdirs,
                quote_includes = tag.quote_includes,
                replace_labels = tag.replace_labels,
                sha256 = tag.sha256,
                source_subdir = tag.source_subdir,
                split_packages = tag.split_packages,
                strip_prefix = tag.strip_prefix,
                url = tag.url,
            )
            repository = tag.name.replace("-", "_")
            cmake_project(name = "corpus_" + repository, **attributes)
            cmake_survey(
                name = "survey_" + repository,
                **(attributes | ({"convert_flags": []} if tag.diagnose_defaults else {}))
            )
            surveys[_build_file("survey_" + repository)] = tag.name
    survey_summary(name = "corpus_survey", surveys = surveys)

corpus = module_extension(
    implementation = _corpus_impl,
    tag_classes = {
        "cuda": _cuda,
        "install": _install,
        "project": _project,
    },
)

def _elements_hub_impl(rctx):
    rctx.file("BUILD.bazel", "")
    for name, repository in rctx.attr.repositories.items():
        package = name.removesuffix(".bst").replace(":", "/")
        build_file = ("""\
load("@bonanza_rules//:analyzed.bzl", "analyzed")

analyzed(
    name = "{}",
    target = "@{}//:{}",
    visibility = ["//visibility:public"],
)
""" if rctx.attr.analyze_only else """\
alias(
    name = "{}",
    actual = "@{}//:{}",
    tags = {},
    visibility = ["//visibility:public"],
)
""")
        rctx.file(package + "/BUILD.bazel", "\n".join([
            build_file.format(target_name, repository, target, ["manual"] if target in rctx.attr.others else [])
            for target_name, target in ({package.rpartition("/")[2]: rctx.attr.target} | {t: t for t in rctx.attr.others}).items()
        ]))

_elements_hub = repository_rule(
    implementation = _elements_hub_impl,
    attrs = {
        "analyze_only": attr.bool(doc = "Whether targets only tell if there are errors in the converted build files."),
        "others": attr.string_list(doc = "Names of targets to provide under their own name as well, for when these get asked for."),
        "repositories": attr.string_dict(),
        "target": attr.string(default = "all_converted_targets", doc = "Name of the target of each repository."),
    },
)

def _partially_built(elements, interfaces):
    """Returns the names of elements that have any in their sandbox with an interface, or that use such an element."""
    result = {}
    layouts = {name: [d for _, names in element["layout"] for d in names] for name, element in elements.items()}
    for _ in elements:
        found = {
            name: None
            for name, dependencies in layouts.items()
            if name not in result and [d for d in dependencies if d in result or d in interfaces]
        }
        if not found:
            break
        result |= found
    return result

def _used_interfaces(elements):
    """Returns the names of elements of which others can have the interface in their sandbox."""
    build_tools = _build_tools(elements)
    result = {}
    for name in elements:
        # Filter elements have the interface of what they filter.
        source = filtered_name(name, elements)
        if has_interface(source, elements[source]) and not (
            source_converter(source, elements[source]) == "make" and (name in build_tools or source in build_tools)
        ):
            result[name] = None
    return result

def _build_tools(elements):
    """Returns the names of elements that many others use to build, such as shells and Make.

    These have to be built anyway. Their interfaces would only cause attempts to fail. In
    small projects, an element that several others use may be just another library."""
    counts = {}
    builds = [e for e in elements.values() if e["type"] == "build"]
    for element in builds:
        for name in {d: None for _, names in element["layout"] for d in names}:
            counts[name] = counts.get(name, 0) + 1
    return {name: None for name, count in counts.items() if count >= 10 and count * 10 >= len(builds) * 3}

# Errors have a limited size. update-needed has the same number.
NEEDED_PARTS = 8

def _inspected_element(element, order):
    """Returns the part of an element that inspect-compiler uses, as JSON."""
    dependencies = {d: None for _, names in element["layout"] for d in names}
    return json.encode({
        "commands": element["commands"],
        "layout": element["layout"],
        "order": sorted(dependencies, key = order.get),
        "public": {"environment": element["public"]["environment"]},
        "type": "compiler",
    })

def _has_tests(name, known):
    return name in known.get("tests", [])

def _made_from(name, element, known):
    """Returns what the description of an element depends on apart from its sources, as JSON."""
    return json.encode({
        "element": {key: value for key, value in element.items() if key != "sources"},
        "tests": _has_tests(name, known),
    })

def _elements_impl(module_ctx):
    # Repos of extensions are not visible under their own names, so form
    # canonical labels.
    own = str(Label("@sdk_toolchains//:BUILD.bazel")).removesuffix("sdk_toolchains//:BUILD.bazel")
    base = str(Label("@freedesktop_sdk//:BUILD.bazel")).removesuffix("freedesktop_sdk//:BUILD.bazel")
    lock = json.decode(module_ctx.read(Label("@bst_elements//:elements.json")))
    elements = {name: element for name, element in lock_elements(lock).items() if element.get("type")}
    order = {name: i for i, name in enumerate(lock["order"])}

    # What is there for elements in partly_known only takes others into account that get
    # converted from their sources, by asking their build system.
    known = json.decode(module_ctx.read(Label("@bst_settings//:needed.json")))
    needed = known["needed"]
    partly_known = {name: None for name in known["partly_known"]}
    used_interfaces = _used_interfaces(elements)
    partially_built = _partially_built(elements, used_interfaces)
    prebuilt = prebuilt_elements(elements, lock["order"])
    describable = [
        name
        for name, element in elements.items()
        if name not in prebuilt and has_actions(element) and has_interface(name, element)
    ]
    descriptions_index = Label("@bst_settings//:descriptions/index.json")
    described = {name: None for name in json.decode(module_ctx.read(descriptions_index))["elements"]}
    descriptions = {name: None for name in elements if name.removesuffix(".bst").replace(":", "/") in described}
    assembled = {}
    if SINGLE_BUILD_PLATFORM:
        descriptions = {name: None for name in describable}

        # Those that run what they build themselves have more steps, which have no targets.
        assembled = {name: None for name in describable if name not in known.get("runs_programs", [])}

    def description_of(name):
        """Returns attributes of the stored_description() repositories of an element."""
        package = name.removesuffix(".bst").replace(":", "/")
        source = {"description": "{}described_sdk//{}:description".format(own, package)} if SINGLE_BUILD_PLATFORM else {"index": descriptions_index}
        return {"element": package} | source

    profiled = {}
    integrated = {}
    prefixes = {name: own if name in partially_built else base for name in elements}
    artifacts = {name: "{}{}//:BUILD.bazel".format(prefix, artifact_name(name)) for name, prefix in prefixes.items()}
    for name, element in elements.items():
        dependencies = {d: artifacts[d] for _, names in element["layout"] for d in names}
        artifact_label = action_target(name) if name in descriptions else "@freedesktop_sdk" + target_name(name)
        interfaces = [d for d in dependencies if d in used_interfaces]
        plan = None
        if element["type"] == "build" and runs_integration(element, elements):
            integration_plan(
                name = integration_plan_name(repository_name(name)),
                dependencies = dependencies,
                interfaces = interfaces,
                layout = json.encode(element["layout"]),
                repository = repository_name(name),
                program = base + "integration_plan//:plan-integration",
                tools = base + "integration_tools//:BUILD.bazel",
            )
            plan = "{}{}//:plan.json".format(own, integration_plan_name(repository_name(name)))
        if name in partially_built:
            offered = interfaces if element["type"] == "build" else []
            learned = needed.get(name, [])

            # Those that are needed get built anyway, so check whether that's still true.
            unknown = [
                d
                for d in offered
                if name not in needed or name in partly_known and (d in learned or source_converter(d, elements[d]) in ["make", None])
            ]
            partially_built_element(
                name = built_name(name),
                base = base,
                dependencies = dependencies,
                element = json.encode(element),
                element_name = name,
                integration_plan = plan,
                interfaces = offered,
                needed = [d for d in learned if d not in unknown],
                unknown = unknown,
            )
            artifact(name = artifact_name(name), element_name = name)
            if name not in descriptions:
                artifact_label = "{}{}//:artifact".format(own, artifact_name(name))
        if element["type"] == "compose" and element["integrate"]:
            integrated[name] = integrated_name(repository_name(name))
            integrated_element(
                name = integrated[name],
                artifact = artifacts[name],
                dependencies = dependencies,
                element = json.encode(element),
                comparison = base + "index//:compare-image",
                index = base + "index//:create-index",
                integration = base + "integration_tools//:BUILD.bazel",
                interfaces = interfaces,
                repository = repository_name(name),
                program = base + "integration//:convert-integration",
            )
        attributes = {}
        if element["type"] == "build":
            if name in descriptions:
                stored_description(
                    name = inspected_name(repository_name(name)),
                    part = "compiler.json",
                    **description_of(name)
                )
            else:
                inspected_compiler(
                    name = inspected_name(repository_name(name)),
                    dependencies = dependencies,
                    element = _inspected_element(element, order),
                    interfaces = interfaces,
                    program = base + "compiler_inspection//:inspect-compiler",
                    repository = repository_name(name),
                )
            element_compiler(name = compiler_name(repository_name(name)), element_name = name)
            sdk_toolchain(
                name = toolchain_name(stages()[name]),
                dependencies = dependencies,
                element_name = name,
                layout = json.encode(element["layout"]),
                program = base + "toolchain//:create-toolchain",
                stage = stages()[name],
            )
            if element["sources"]:
                attributes["sources"] = "{}{}//:BUILD.bazel".format(base, sources_name(name))
        converter = source_converter(name, element)
        conversion = {}
        if converter:
            configures = converter == "make" and is_configured_separately(element)
            staging = dict(
                element = json.encode({key: element[key] for key in ["build-root", "sources"]}),
                environment = action_environment(element),
                modules = ["{}{}//:BUILD.bazel".format(base, module) for module in source_programs(element)],
                **attributes
            )
            for sources_repository in [narrowed_name, complete_name] + ([configure_sources_name] if configures else []):
                narrowed_sources(
                    name = sources_repository(repository_name(name)),
                    for_configure = sources_repository == configure_sources_name,
                    digest = sources_repository == narrowed_name and name in descriptions and not SINGLE_BUILD_PLATFORM,
                    keep_code = sources_repository == complete_name,
                    list_code = converter == "make" and sources_repository != configure_sources_name,
                    program = base + "narrowing//:narrow-sources",
                    **staging
                )
            has_git = bool([s for s in element["sources"] if s["kind"] in ["git_module", "git_repo"]])
            for kind in ["description", "repository"] if has_git else []:
                narrowed_sources(
                    name = git_name(repository_name(name), kind),
                    git = kind,
                    program = base + "git_description//:narrow-sources",
                    **staging
                )
            count = attempts(converter)
            introspection = dict(
                attempts = count,
                converter = base + (
                    "converter_make//:compiler-stand-in" if converter == "make" else "converter_{}//:convert-element-{}".format(converter, converter)
                ),
                dependencies = dependencies,
                element = json.encode({key: value for key, value in element.items() if key != "sources"}),
                git = base + "git//:git-stand-in",
                has_git = has_git,
                integration = base + "integration_replay//:BUILD.bazel" if plan else None,
                integration_plan = plan,
                interfaces = interfaces,
                repository = repository_name(name),
                program = base + ("dry_run//:dry-run-element" if converter == "make" else "introspection//:introspect-element"),
            )
            if converter == "make":
                introspected_element(
                    name = profiled_name(repository_name(name)),
                    profile = True,
                    **introspection
                )
                profiled[name] = repository_name(name)
            for attempt in range(configure_attempts() if configures else 0):
                configure_headers(
                    name = configure_headers_name(repository_name(name), attempt),
                    attempt = attempt,
                    interfaces = introspection["interfaces"],
                    repository = repository_name(name),
                    program = base + "configure_headers//:configure-headers",
                )
                configured_element(
                    name = configured_name(repository_name(name), attempt),
                    attempt = attempt,
                    converter = base + "configure//:build-tracer",
                    dependencies = dependencies,
                    # An edit of other commands doesn't repeat it.
                    element = json.encode({key: value for key, value in element.items() if key != "sources"} | {
                        "commands": element["commands"][:element["configure"]],
                    }),
                    git = introspection["git"],
                    has_git = has_git,
                    integration = introspection["integration"],
                    integration_plan = plan,
                    interfaces = introspection["interfaces"],
                    repository = repository_name(name),
                    program = base + "configure//:configure-element",
                )
                if attempt:
                    kept_sources(
                        name = kept_name(repository_name(name), attempt, configures = True),
                        attempt = attempt,
                        configures = True,
                        program = base + "copying//:copy-listed",
                        repository = repository_name(name),
                    )
            if name in descriptions:
                stored_description(
                    name = introspected_name(repository_name(name), 0),
                    part = "introspection",
                    **(description_of(name) | ({} if SINGLE_BUILD_PLATFORM else {
                        "digest": "{}{}//:narrowed/digest".format(own, narrowed_name(repository_name(name))),
                        "made_from": _made_from(name, element, known),
                    }))
                )
            for attempt in range(count if name not in descriptions else 0):
                introspected_element(
                    name = introspected_name(repository_name(name), attempt),
                    attempt = attempt,
                    tests = converter == "make" and name in known.get("tests", []),
                    **introspection
                )
                if attempt:
                    kept_sources(
                        name = kept_name(repository_name(name), attempt),
                        attempt = attempt,
                        program = base + "copying//:copy-listed",
                        repository = repository_name(name),
                    )
            if has_interface(name, element):
                element_interface(
                    attempts = count,
                    name = interface_name(repository_name(name)),
                    repository = repository_name(name),
                )
            conversion["converter"] = converter
            element_sandbox(
                name = sandbox_name(name),
                action_targets = {d: action_target(d, assembled) for d in dependencies} if name in descriptions else {},
                converter = converter,
                dependencies = dependencies,
                element_name = name,
                environment = json.encode(element["public"]["environment"]),
                layout = json.encode(element["layout"]),
                program = base + "sandbox//:run-in-sandbox",
            )
        source = filtered_name(name, elements)
        if has_interface(source, elements[source]):
            if source != name:
                filtered_interface(
                    name = interface_name(repository_name(name)),
                    element = json.encode(element),
                    filtered = element["layout"][0][1][0],
                    repository = repository_name(name),
                    program = base + "interface_filter//:filter-interface",
                )
                conversion["filters_interface"] = True
            configure_interface(
                name = configure_interface_name(repository_name(name)),
                element_name = name,
                program = base + "configure_headers//:configure-headers",
            )
        if name in used_interfaces:
            compared_element(
                name = compared_name(name),
                artifact = artifacts[name],
                element_name = name,
                program = base + "comparison//:compare-interface",
            )
        bst_element(
            name = repository_name(name),
            artifact_label = artifact_label,
            assembling_program = base + "assembly//:assemble-artifact",
            base = base,
            built = "{}{}//:BUILD.bazel".format(prefixes[name], built_name(name)),
            described = name in descriptions,
            element = json.encode(element),
            element_name = name,
            program = base + "conversion//:convert-element",
            trace_converter = base + "converter_trace//:convert-element-trace",
            **(attributes | conversion)
        )
    sdk_toolchains(name = "sdk_toolchains", stages = stages().values())

    # All elements that use Rust have the same compiler.
    layouts = [rust_layout(e) for e in elements.values() if e["type"] == "build" and rust_layout(e)]
    layout = layouts[0] if layouts else []
    sdk_rust_toolchain(
        name = "sdk_rust_toolchain",
        elements = {
            name: artifacts[name]
            for _, names in layout
            for name in names
        },
        layout = json.encode(layout),
        program = base + "rust_toolchain//:create-rust-toolchain",
    )
    may_need = [name for name in partially_built if elements[name]["type"] == "build"]
    for i in range(NEEDED_PARTS):
        needed_elements(
            name = "needed_{}".format(i),
            elements = may_need[i::NEEDED_PARTS],
            repository = "needed_{}".format(i),
        )

    def compilers_of(key):
        compilers = known.get(key, {})
        return {name: compilers[name] for name in lock["order"] if name in compilers}

    compilers, rust_compilers = compilers_of("compilers"), compilers_of("rust_compilers")

    def build_files(descriptions = None, **kwargs):
        return {
            name.removesuffix(".bst").replace(":", "/"): action_build_file(
                name,
                element,
                artifact = artifacts[name],
                assembled = assembled,
                base = base,
                compiler = compiler_parts(element, compilers, rust_compilers),
                environment = action_environment(element),
                groups = known.get("groups", {}).get(name, 8),
                integrates = element["type"] == "build" and runs_integration(element, elements),
                modules = source_programs(element),
                needed = needed.get(name),
                needed_later = known.get("needed_later", {}).get(name, []),
                needed_configure_sources = known.get("configure_sources", {}).get(name, []),
                needed_sources = known.get("sources", {}).get(name, []),
                own_compiler = compilers.get(name, []),
                prebuilt = prebuilt,
                program_rounds = known.get("program_rounds", {}).get(name, 1),
                runs_programs = name in known.get("runs_programs", []),
                sources = sources_name(name),
                description = descriptions[name] if descriptions else None,
                **kwargs
            )
            for name, element in elements.items()
            if (name in prebuilt or has_actions(element)) and (descriptions == None or name in descriptions)
        }

    action_files = build_files()
    for name, element in elements.items():
        if element["type"] == "bazel":
            repository = authored_name(repository_name(name))
            authored_sources(
                name = repository,
                element = json.encode({"build-root": "/", "sources": element["sources"]}),
                element_name = name,
                environment = action_environment(element),
                modules = ["{}{}//:BUILD.bazel".format(base, module) for module in source_programs(element)],
                program = base + "narrowing//:narrow-sources",
                sources = "{}{}//:BUILD.bazel".format(base, sources_name(name)) if element["sources"] else None,
            )
            action_files[name.removesuffix(".bst").replace(":", "/")] = authored_build_file(name, element, own + repository)
    for name in assembled:
        action_files[name.removesuffix(".bst").replace(":", "/")] += assembled_build_file(
            name,
            "{}{}//:artifact".format(own, repository_name(name)),
            source_converter(name, elements[name]),
        )
    action_elements(name = "action_sdk", build_files = action_files)

    # A build of all elements shouldn't compile what only tests need, or wait for these.
    action_elements(
        name = "tested_sdk",
        build_files = {
            package: build_file
            for package, build_file in build_files(tests = True).items()
            if "element_test(" in build_file
        },
    )

    # For repositories of elements. If these can't be part of this build, update-descriptions
    # stores them for the next.
    filtered = {name: element["layout"][0][1][0] for name, element in elements.items() if element["type"] == "filter" and filtered_name(name, elements) in describable}
    description_files = build_files(descriptions = {
        name: {
            "converter": converter_label(source_converter(name, elements[name])),
            "deps": [d for _, names in elements[name]["layout"] for d in names if d in describable or d in filtered],
            "inspected": _inspected_element(elements[name], order),
            "made_from": _made_from(name, elements[name], known),
            "repository": json.encode({
                "package_path": "external/{}{}".format(own.removeprefix("@@"), repository_name(name)),
                "repositories": {
                    d: repository_name(d)
                    for _, names in elements[name]["layout"]
                    for d in names
                    if d != RUST_COMPILER
                },
                "repository": repository_name(name),
                "tests": _has_tests(name, known),
                "toolchain_copts": COMMON_COPTS,
            }),
        }
        for name in describable
    })
    for name in descriptions:
        package = name.removesuffix(".bst").replace(":", "/")
        description_files[package] += repository_description_build_file(name) if SINGLE_BUILD_PLATFORM else current_description_build_file(name, [
            "@{}//:introspection".format(introspected_name(repository_name(name), 0)),
            "@{}//:compiler.json".format(inspected_name(repository_name(name))),
        ])
    action_elements(
        name = "described_sdk",
        build_files = description_files | {
            name.removesuffix(".bst").replace(":", "/"): filter_description_build_file(name, elements[name], other)
            for name, other in filtered.items()
        },
    )

    # These always fail, so are not in the same repository.
    action_elements(
        name = "requested_sdk",
        build_files = {
            name.removesuffix(".bst").replace(":", "/"): requests_build_file(name)
            for name, element in elements.items()
            if element["type"] == "build" and name not in prebuilt and has_actions(element)
        },
    )
    _elements_hub(
        name = "converted_sdk",
        repositories = {name: repository_name(name) for name in elements},
    )
    _elements_hub(
        name = "assembled_sdk",
        repositories = {name: repository_name(name) for name in elements},
        target = "artifact",
    )
    _elements_hub(
        name = "profiled_sdk",
        repositories = {name: profiled_name(repository) for name, repository in profiled.items()},
        target = "profile.json",
    )
    _elements_hub(
        name = "integrated_sdk",
        others = ["compared"],
        repositories = integrated,
        target = "integrated",
    )
    _elements_hub(
        name = "compilers_sdk",
        repositories = {name: inspected_name(repository_name(name)) for name, element in elements.items() if element["type"] == "build"},
        target = "compiler.json",
    )
    _elements_hub(
        name = "analyzed_sdk",
        analyze_only = True,
        repositories = {name: repository_name(name) for name in elements},
    )

elements = module_extension(
    doc = "Declares repositories for all elements of freedesktop-sdk, and @converted_sdk to refer to all of them.",
    implementation = _elements_impl,
)
