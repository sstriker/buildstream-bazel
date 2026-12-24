"""Module extension that declares @ubuntu_rootfs."""

load(":ubuntu_rootfs.bzl", "ubuntu_rootfs")

def _rootfs_impl(_module_ctx):
    ubuntu_rootfs(
        name = "ubuntu_rootfs",
        lock = "//:rootfs.lock",
    )

rootfs = module_extension(implementation = _rootfs_impl)
