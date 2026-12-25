"""Module extension that declares @converter_tools."""

load(":converter_tools.bzl", "converter_tools")

def _tools_impl(_):
    converter_tools(name = "converter_tools")

tools = module_extension(implementation = _tools_impl)
