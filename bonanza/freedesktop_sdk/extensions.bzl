"""Module extension that declares @freedesktop_sdk, and repositories for its elements and their sources."""

load(":repositories.bzl", "artifact", "artifact_name", "built_element", "built_name", "driver_files", "elements_repo", "lock_elements", "selected_files", "sources_name")
load(":sources.bzl", "declare_sources", "element_sources")

def _freedesktop_sdk_impl(mctx):
    lock = json.decode(mctx.read(Label("@bst_elements//:elements.json")))
    elements = lock_elements(lock)
    for name, element in elements.items():
        if element["sources"]:
            element_sources(
                name = sources_name(name),
                own_name = sources_name(name),
                sources = json.encode(element["sources"]),
            )
        built_element(name = built_name(name), element = json.encode(element), element_name = name)
        artifact(name = artifact_name(name), element_name = name)
    declare_sources([element["sources"] for element in elements.values()])
    for name, files in driver_files().items():
        selected_files(name = name, files = files)

    # What assembles compilers in bonanza_rules.
    selected_files(name = "toolchain", files = ["@converter_tools//:bin/create-toolchain"])
    selected_files(name = "rust_toolchain", files = ["@converter_tools//:bin/create-rust-toolchain"])

    # What tells which compiler an element uses.
    selected_files(name = "compiler_inspection", files = ["@converter_tools//:bin/build-tracer", "@converter_tools//:bin/inspect-compiler", "@converter_tools//:bin/recognize-toolchain"])

    # What converts elements in bonanza_rules without building them.
    selected_files(name = "introspection", files = ["@converter_tools//:bin/introspect-element"])

    # What configures some of them before that. Changes of what converts these don't
    # repeat this.
    selected_files(name = "configure", files = ["@converter_tools//:bin/build-tracer", "@converter_tools//:bin/configure-element"])

    # What determines which headers of other elements that has.
    selected_files(name = "configure_headers", files = ["@converter_tools//:bin/configure-headers"])

    # What has filter elements not need the element that they filter to be built.
    selected_files(name = "interface_filter", files = ["@converter_tools//:bin/filter-interface"])

    # What tells which files integration commands create. What builds and converts elements
    # only uses the output of that, with integration_replay. See cmd/plan-integration.
    selected_files(name = "integration_tools", files = ["@converter_tools//:bin/build-tracer", "@converter_tools//:bin/integration-stand-in"])
    selected_files(name = "integration_plan", files = ["@converter_tools//:bin/plan-integration"])
    selected_files(name = "integration_replay", files = ["@converter_tools//:bin/build-tracer", "@converter_tools//:bin/integration-replay"])

    # What converts integration commands of images, and what runs these as actions.
    selected_files(name = "integration", files = ["@converter_tools//:bin/convert-integration"])
    selected_files(name = "index", files = ["@converter_tools//:bin/compare-image", "@converter_tools//:bin/create-index"])

    # What puts together what targets of converted elements build.
    selected_files(name = "assembly", files = ["@converter_tools//:bin/assemble-artifact"])

    # The same, for elements whose build system can't tell what it would do.
    selected_files(name = "dry_run", files = ["@converter_tools//:bin/dry-run-element"])
    selected_files(name = "converter_make", files = ["@converter_tools//:bin/build-tracer", "@converter_tools//:bin/compiler-stand-in", "@converter_tools//:bin/convert-element-trace"])

    # Separate, so that a change doesn't repeat the builds that don't use it.
    selected_files(name = "comparison", files = ["@converter_tools//:bin/compare-interface"])
    selected_files(name = "narrowing", files = ["@converter_tools//:bin/narrow-sources"])

    # What provides code that an attempt to convert an element found out to need.
    selected_files(name = "copying", files = ["@converter_tools//:bin/copy-listed"])

    # What takes the place of Git in conversions, and what describes repositories for that.
    selected_files(name = "git", files = ["@converter_tools//:bin/git-stand-in"])
    selected_files(name = "git_description", files = ["@converter_tools//:bin/git-stand-in", "@converter_tools//:bin/narrow-sources"])

    # What writes the BUILD files of elements, including those that others convert.
    selected_files(name = "conversion", files = ["@converter_tools//:bin/convert-element"])
    selected_files(name = "converter_trace", files = ["@converter_tools//:bin/convert-element-trace"])
    selected_files(name = "converter_cargo", files = ["@converter_tools//:bin/convert-element-cargo"])
    selected_files(name = "converter_cmake", files = ["@converter_tools//:bin/convert-element-cmake"])
    selected_files(name = "converter_meson", files = ["@converter_tools//:bin/convert-element-meson"])
    selected_files(name = "converter_pyproject", files = ["@converter_tools//:bin/convert-element-pyproject"])
    selected_files(name = "sandbox", files = ["@converter_tools//:bin/run-in-sandbox"])
    elements_repo(
        name = "freedesktop_sdk",
        elements = {
            name: "recorded" if element.get("type") == "build" else ""
            for name, element in elements.items()
        },
    )

freedesktop_sdk = module_extension(implementation = _freedesktop_sdk_impl)
