"""Module extension that declares @converter_tools and @cmake_install_tools."""

load(":converter_tools.bzl", "cmake_install_tools", "converter_tools")

def _tools_impl(_):
    converter_tools(name = "converter_tools")
    cmake_install_tools(name = "cmake_install_tools")

tools = module_extension(implementation = _tools_impl)
