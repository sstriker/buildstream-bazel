"""How other rules get to know the compiler of an element."""

def compiler_name(repository):
    """Returns the name of the element_compiler(), given that of the bst_element()."""
    return "compiler_" + repository.removeprefix("bst_")

def read_compiler(rctx, prefix, repository):
    """Returns the element_compiler() of an element, given the name of its bst_element()."""
    directory = rctx.path(Label("@@{}{}//:BUILD.bazel".format(prefix, compiler_name(repository)))).dirname
    return json.decode(rctx.read(directory.get_child("compiler.json")))
