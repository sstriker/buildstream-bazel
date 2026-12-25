"""Running Python in repository rules, without requiring workers to provide it."""

def rootfs_python(enter):
    """Returns how to run the Python of the rootfs outside of its sandbox.

    Args:
      enter: The path of @ubuntu_rootfs//:enter.sh.
    """
    root = "{}/root".format(enter.dirname)
    libraries = root + "/usr/lib/x86_64-linux-gnu"
    return struct(
        command = [
            libraries + "/ld-linux-x86-64.so.2",
            "--library-path",
            libraries,
            root + "/usr/bin/python3.12",
            "-B",
        ],
        environment = {"PYTHONHOME": root + "/usr"},
    )
