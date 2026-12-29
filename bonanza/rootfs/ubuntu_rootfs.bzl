"""A pinned Ubuntu rootfs, with a C/C++ toolchain that uses its compiler.

Bonanza's workers only provide a base system, and cannot run actions inside of
an OCI image. This repository rule stands in for one. It provides:

- `root/`: the rootfs itself.
- `enter.sh`: runs a command with the rootfs as its root directory.
- `:cc_toolchain`: a toolchain that invokes the rootfs's GCC directly.
"""

_MIRROR = "https://snapshot.ubuntu.com/ubuntu"

_PROOT_URL = "https://github.com/proot-me/proot/releases/download/v5.3.0/proot-v5.3.0-x86_64-static"
_PROOT_SHA256 = "d1eb20cb201e6df08d707023efb000623ff7c10d6574839d7bb42d0adba6b4da"

# Shared libraries that GCC and binutils need beyond the ones that are part of
# the base system of the workers.
_HOST_LIBS = [
    "libbfd-*.so",
    "libctf-nobfd.so.0",
    "libctf.so.0",
    "libgmp.so.10",
    "libgprofng.so.0",
    "libisl.so.23",
    "libjansson.so.4",
    "libmpc.so.3",
    "libmpfr.so.6",
    "libopcodes-*.so",
    "libsframe.so.1",
    "libz.so.1",
    "libzstd.so.1",
]

_TOOLS = {
    "ar": "x86_64-linux-gnu-ar",
    "as": "x86_64-linux-gnu-as",
    "cpp": "x86_64-linux-gnu-cpp-13",
    "dwp": "x86_64-linux-gnu-dwp",
    "gcc": "x86_64-linux-gnu-gcc-13",
    "gcov": "x86_64-linux-gnu-gcov-13",
    "gfortran": "x86_64-linux-gnu-gfortran-13",
    "ld": "x86_64-linux-gnu-ld.bfd",
    "nm": "x86_64-linux-gnu-nm",
    "objcopy": "x86_64-linux-gnu-objcopy",
    "objdump": "x86_64-linux-gnu-objdump",
    "strip": "x86_64-linux-gnu-strip",
}

_COMPILERS = ["cpp", "gcc", "gfortran"]

_WRAPPER = """#!/bin/sh
root=${{0%/*}}/../root
export LD_LIBRARY_PATH="${{0%/*}}/../hostlibs"
{prepare}exec "$root/usr/bin/{tool}"{flags} "$@"
"""

# Headers of the packages in the rootfs: GCC replaces "=" by the sysroot.
_COMPILER_PREPARE = """\
for arg; do
    shift
    case $arg in
    -isystem/usr/*) arg="-isystem=${arg#-isystem}" ;;
    esac
    set -- "$@" "$arg"
done
"""

# -B lets GCC find the wrappers of as and ld.
_COMPILER_FLAGS = ' --sysroot="$root" -B"${0%/*}/" -no-canonical-prefixes -fno-canonical-system-headers'

_BUILD = """\
load("@rules_cc//cc:defs.bzl", "cc_toolchain")
load("@rules_cc//cc/private/toolchain:unix_cc_toolchain_config.bzl", "cc_toolchain_config")

package(default_visibility = ["//visibility:public"])

exports_files(["enter.sh", "proot"])

# Everything that is needed to run commands inside of the rootfs.
filegroup(
    name = "rootfs",
    srcs = ["enter.sh", "proot", "proot.bin", "proot.py", "root"],
)

# What compile and link actions need. Like above, name directories instead of
# using glob(): the rootfs then takes a single target, not thousands of them.
filegroup(
    name = "compiler_files",
    srcs = ["bin", "hostlibs", "root"],
)

cc_toolchain_config(
    name = "cc_toolchain_config",
    abi_libc_version = "glibc_2.39",
    abi_version = "gcc-13",
    compile_flags = ["-fstack-protector", "-Wall", "-Wunused-but-set-parameter", "-Wno-free-nonheap-object", "-fno-omit-frame-pointer"],
    compiler = "gcc",
    coverage_compile_flags = ["--coverage"],
    coverage_link_flags = ["--coverage"],
    cpu = "k8",
    cxx_flags = ["-std=c++17"],
    dbg_compile_flags = ["-g"],
    host_system_name = "local",
    link_flags = ["-Wl,-z,relro,-z,now", "-pass-exit-codes"],
    link_libs = ["-lstdc++", "-lm"],
    opt_compile_flags = ["-g0", "-O2", "-D_FORTIFY_SOURCE=1", "-DNDEBUG", "-ffunction-sections", "-fdata-sections"],
    opt_link_flags = ["-Wl,--gc-sections"],
    target_libc = "glibc_2.39",
    target_system_name = "local",
    tool_paths = {tool_paths},
    toolchain_identifier = "ubuntu_rootfs_gcc",
    unfiltered_compile_flags = [
        "-Wno-builtin-macro-redefined",
        "-D__DATE__=\\"redacted\\"",
        "-D__TIMESTAMP__=\\"redacted\\"",
        "-D__TIME__=\\"redacted\\"",
    ],
)

cc_toolchain(
    name = "gcc",
    all_files = ":compiler_files",
    ar_files = ":compiler_files",
    as_files = ":compiler_files",
    compiler_files = ":compiler_files",
    dwp_files = ":compiler_files",
    linker_files = ":compiler_files",
    objcopy_files = ":compiler_files",
    strip_files = ":compiler_files",
    supports_param_files = True,
    toolchain_config = ":cc_toolchain_config",
    toolchain_identifier = "ubuntu_rootfs_gcc",
)

toolchain(
    name = "cc_toolchain",
    exec_compatible_with = ["@platforms//cpu:x86_64", "@platforms//os:linux"],
    target_compatible_with = ["@platforms//cpu:x86_64", "@platforms//os:linux"],
    toolchain = ":gcc",
    toolchain_type = "@rules_cc//cc:toolchain_type",
)
"""

def _download_packages(rctx, output):
    """Downloads the packages in the lockfile, all at the same time.

    Letting make_rootfs.py do this would be simpler, but every package would
    then be downloaded again whenever anything that it uses changes. These
    downloads are pinned by their hash, so they are cached one by one.
    """
    snapshot = None
    downloads = []
    for line in rctx.read(rctx.attr.lock).splitlines():
        if not line or line.startswith("#"):
            continue
        key, value = line.split(" ")
        if key == "snapshot":
            snapshot = value
            continue
        downloads.append(rctx.download(
            url = "{}/{}/{}".format(_MIRROR, snapshot, value),
            output = "{}/{}".format(output, value.split("/")[-1]),
            sha256 = key,
            block = False,
        ))
    for download in downloads:
        download.wait()

def _ubuntu_rootfs_impl(rctx):
    _download_packages(rctx, "packages")
    result = rctx.execute(
        ["python3", rctx.path(rctx.attr._make_rootfs), rctx.path(rctx.attr.lock), "packages", "root"],
        timeout = 1800,
    )
    if result.return_code != 0:
        fail("Failed to assemble rootfs: " + result.stderr)
    rctx.delete("packages")
    rctx.download(url = _PROOT_URL, output = "proot.bin", sha256 = _PROOT_SHA256, executable = True)
    rctx.file("enter.sh", rctx.read(rctx.attr._enter), executable = True)
    rctx.file("proot", rctx.read(rctx.attr._proot_sh), executable = True)
    rctx.file("proot.py", rctx.read(rctx.attr._proot_py))

    for name, tool in _TOOLS.items():
        rctx.file(
            "bin/" + name,
            _WRAPPER.format(
                tool = tool,
                flags = _COMPILER_FLAGS if name in _COMPILERS else "",
                prepare = _COMPILER_PREPARE if name in _COMPILERS else "",
            ),
            executable = True,
        )
    result = rctx.execute(["sh", "-c", """
        set -e
        mkdir hostlibs
        cd hostlibs
        for pattern in "$@"; do
            for f in ../root/usr/lib/x86_64-linux-gnu/$pattern; do
                cp -L "$f" "$(basename "$f")"
            done
        done
    """, "sh"] + _HOST_LIBS)
    if result.return_code != 0:
        fail("Failed to collect libraries of the compiler: " + result.stderr)

    tool_paths = {name: "bin/" + name for name in _TOOLS if name not in ("as", "gfortran")}
    rctx.file("BUILD.bazel", _BUILD.replace("{tool_paths}", repr(tool_paths)))

ubuntu_rootfs = repository_rule(
    implementation = _ubuntu_rootfs_impl,
    attrs = {
        "lock": attr.label(mandatory = True, doc = "Lockfile written by lock_rootfs.py."),
        "_enter": attr.label(default = "//:enter.sh"),
        "_make_rootfs": attr.label(default = "//:make_rootfs.py"),
        "_proot_py": attr.label(default = "//:proot.py"),
        "_proot_sh": attr.label(default = "//:proot.sh"),
    },
)
