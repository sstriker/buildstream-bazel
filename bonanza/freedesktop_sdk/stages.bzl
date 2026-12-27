"""The compilers that freedesktop-sdk uses while it builds itself.

It starts from a binary seed, whose compiler builds one for a C library that
does not exist yet, and so on. Every element thereby has a stage: that of the
compiler which is in its sandbox. Converted elements use that same compiler.
"""

# Names of elements that provide compilers, starting with the last one.
_COMPILERS = [
    ("components/gcc.bst", "sdk"),
    ("bootstrap/gcc.bst", "bootstrap"),
    ("bootstrap/build/gcc-stage2.bst", "stage2"),
    ("bootstrap/build/gcc-stage1.bst", "stage1"),
    ("bootstrap/base-sdk/binary-seed.bst", "seed"),
]

# Seeds and compilers of the junction that builds for i686.
_JUNCTION = "cross-compilers/freedesktop-sdk-i686.bst:"

STAGES = [stage for _, stage in _COMPILERS] + ["i686_stage1", "i686_seed"]

# Stages whose compiler has no C library in any sandbox, as they only build that.
STAGES_WITHOUT_LIBC = ["i686_stage1"]

# What the compilers need to run, and to create programs.
_PARTS = [
    "binary-seed",
    "gcc-libs",
    "glibc",
    "gmp",
    "libisl",
    "linux-headers",
    "mpc",
    "mpfr",
    "symlinks",
    "zlib-ng",
    "zstd",
]

# Like the CFLAGS of nearly all elements, except for what Bazel adds itself.
SDK_COPTS = [
    "-O2",
    "-g",
    "-Wp,-D_FORTIFY_SOURCE=3",
    "-Wp,-D_GLIBCXX_ASSERTIONS",
    "-fexceptions",
    "-fstack-protector-strong",
    "-grecord-gcc-switches",
    "-fasynchronous-unwind-tables",
    "-fstack-clash-protection",
    "-fcf-protection",
    "-fno-omit-frame-pointer",
    "-mno-omit-leaf-frame-pointer",
]

def _base_name(element):
    return element.rpartition("/")[2].removesuffix(".bst")

def stage_of(element):
    """Returns the stage of an element's compiler, or None if it has none."""
    names = [name for _, names in element["layout"] for name in names]
    for compiler, stage in _COMPILERS:
        if compiler in names:
            return stage
        if _JUNCTION + compiler in names:
            return "i686_" + stage
    return None

def is_toolchain(name, reads):
    """Returns whether a stage's toolchain has what an element provides.

    Args:
      name: The name of the element.
      reads: The files of the element that got used.
    """
    base = _base_name(name)
    if base.startswith("binutils"):
        # Some programs use its libraries.
        return not [r for r in reads if "/include/" in r]
    return base.startswith("gcc") or base in ["binary-seed", "glibc", "linux-headers", "rust"]

def compiler_layout(element):
    """Returns the part of an element's sandbox that is its compiler."""
    result = []
    for location, names in element["layout"]:
        parts = [
            name
            for name in names
            if _base_name(name) in _PARTS or
               (_base_name(name).startswith(("binutils", "gcc")) and _base_name(name) != "gcc-manifest")
        ]
        if parts:
            result.append([location, parts])
    return result

# The element that provides the Rust compiler, and what that needs to run.
_RUST = "components/rust.bst"

_RUST_PARTS = [
    "gcc-libs",
    "glibc",
    "libffi",
    "libxml2",
    "llvm",
    "rust",
    "zlib",
    "zlib-ng",
    "zstd",
]

def rust_layout(element):
    """Returns the part of an element's sandbox that is the Rust compiler, or None if it has none."""
    if not any([_RUST in names for _, names in element["layout"]]):
        return None
    return [
        [location, [name for name in names if _base_name(name) in _RUST_PARTS]]
        for location, names in element["layout"]
    ]

def has_libc(stage, layout):
    """Returns whether programs can be linked. This is not so for the element that builds the C library."""
    libc = "binary-seed" if stage.endswith("seed") else "glibc"
    return bool([name for _, names in layout for name in names if _base_name(name) == libc])
