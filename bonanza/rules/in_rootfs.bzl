"""Running commands of repository rules inside of the rootfs."""

load("@bonanza_freedesktop_sdk//:python.bzl", "rootfs_python")

ROOTFS_ATTRS = {
    "prefixes": attr.label_keyed_string_dict(
        doc = "Repositories declared by cmake_install(), and where to install them.",
    ),
    "_enter": attr.label(default = "@ubuntu_rootfs//:enter.sh"),
    "_tools": attr.label(default = "@converter_tools//:BUILD.bazel"),
}

def run_in_rootfs(rctx, arguments, binds = [], scripts = None, timeout = 3600):
    """Runs a command inside of the rootfs, with CMake and the converters in PATH.

    Args:
      rctx: The repository context. The rule must declare ROOTFS_ATTRS.
      arguments: The command to run.
      binds: Paths to make available, optionally followed by a colon and where to.
      scripts: A directory with enter.py and namespaces.py. If set, user
        namespaces are used, if the worker permits them.
      timeout: The number of seconds after which to give up.
    """
    tools = str(rctx.path(rctx.attr._tools).dirname)
    binds = [tools] + binds

    # Some projects download things while being configured.
    for path in ["/etc/hosts", "/etc/resolv.conf"]:
        if rctx.path(path).exists:
            binds.append(path)
    for arg in arguments:
        if type(arg) == "path":
            binds.append(str(arg.dirname))
    for marker, destination in rctx.attr.prefixes.items():
        binds.append("{}/prefix:{}".format(rctx.path(marker).dirname, destination))
    enter = rctx.path(rctx.attr._enter)
    environment = {}
    command = [enter]
    if scripts:
        # The rootfs has the only Python that there is for sure.
        python = rootfs_python(enter)
        command = python.command + [scripts + "/enter.py", scripts + "/namespaces.py", enter.dirname]
        environment = python.environment
    result = rctx.execute(
        command + arguments,
        environment = environment | {
            "BIND": " ".join(binds),
            "ROOTFS_PATH": "{0}/cmake/bin:{0}/bin:/usr/bin:/usr/sbin".format(tools),
        },
        timeout = timeout,
    )
    if result.return_code != 0:
        fail("{} failed with exit code {}:\n{}\n{}".format(
            rctx.name,
            result.return_code,
            result.stdout[-4000:],
            result.stderr[-4000:],
        ))
    return result
