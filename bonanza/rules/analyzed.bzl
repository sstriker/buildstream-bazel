"""Analyzes targets without building them."""

def _analyzed_impl(_ctx):
    return [DefaultInfo()]

analyzed = rule(
    implementation = _analyzed_impl,
    attrs = {"target": attr.label(mandatory = True)},
    doc = "Has the target be loaded and analyzed, but doesn't provide any of its files.",
)
