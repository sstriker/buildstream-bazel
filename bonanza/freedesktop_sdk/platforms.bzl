"""Execution platforms that have targets use the compiler of their element."""

load(":stages.bzl", "stages")

def compiler_platforms(parent):
    """Declares an execution platform for each compiler that there could be.

    These are for a package without any others, so that the root module can use
    register_execution_platforms() for all of these. All workers are equal, but this is how
    targets choose a toolchain. Register @sdk_toolchains//:all as well.

    Args:
      parent: The platform that stands for the workers. Targets that aren't of an element use
        this one, so register it too, as the first.
    """
    for stage in stages().values():
        native.platform(
            name = "worker_" + stage,
            constraint_values = [Label("//stages:" + stage)],
            parents = [parent],
        )
