# Recognizing toolchains, and having these converge

Status: `recognize-toolchain` does what "Recognize" has for GCC and Clang, and part of
"Converge". The rules in `bonanza/` get the compilers of freedesktop-sdk from it, by way of a
file that `update_toolchains.py` writes. The rest is a design.
[Conversions as actions](conversions-as-actions.md) builds on it.

A project like freedesktop-sdk builds its own compilers, several times over. Elements that
do so aren't like others: what they install becomes the `cc_toolchain()` of the next ones.
Conversions have to know which elements these are, and which toolchains are the same.

## What there is

- **`derive-toolchain`** has CMake inspect a compiler, and writes a `cc_toolchain()` with its
  version, target, flags, and directories of headers and libraries.
- **`unify-toolchains`** merges such results for build types into one toolchain for each pair
  of a platform and a kit, which is a compiler. It gets the names of these pairs. It doesn't
  notice that two pairs have the same toolchain.

`bonanza/freedesktop_sdk/stages.bzl` used to have names of elements: five that provide
compilers, and eleven that these need. This only worked for freedesktop-sdk, and was arbitrary.
Its elements have 22 different sets of those in their sandboxes, for 7 compilers. For example,
183 of the 576 that use the final GCC have GMP, as they depend on it, while that GCC works
without it.

## Recognize

Names don't tell what a toolchain is, but what runs does:

1. A dry run or recording has the path of each compiler that an element runs.
2. That compiler tells the rest: its version and target, the programs it runs (`cc1`, `as`,
   `ld`), and its directories of headers and libraries. `derive-toolchain` has a model for
   most of this. What programs need to run follows from their ELF headers.
3. The files belong to elements, which the sandbox knows. Those are the toolchain. Anything
   else in the sandbox isn't, such as GMP above.

An element that provides the compiler of another is thereby a stage, and following these
gives the entire chain, starting at the one that comes from an import.

What this needs to know differs by family. For GCC and Clang that is little: how to read the
version, which programs these run, and which option prints the directory that only they use.
Rust and Go need recognizers of their own. A recognizer could also know what is special when
*building* that family. GCC compiles its own libraries with the compiler that it just built,
so its build has a stage inside.

`recognize-toolchain inspect` runs in the sandbox of an element. It has each compiler build a
small program, and adds what that uses to what the compiler tells. `recognize-toolchain
converge` then combines the results for all elements.

**Paths aren't enough.** In freedesktop-sdk, two builds of GCC are at
`/cross/bin/x86_64-unknown-linux-gnu-gcc`, and two at `/usr/bin`, all of the same version.
Which element provides the files tells them apart.

**An element can have several.** Of 92 recorded elements that compile code, 4 use the
compiler that they are for, and that of the seed for programs that only run during the build.
Bazel has target and execution platforms for that. The rules only have the first of these.

For those 92 elements, what ran and which elements that was from gives the same 5 compilers
as the names did, without exceptions. The two others are for i686, which has no recordings.

### Results for freedesktop-sdk

`@toolchains_sdk//components/ninja` has the toolchains in the sandbox of that element. On a
cluster, a sandbox for each of 19 of the 22 sets has been inspected. A later run started at
that element and one of the junction for i686, and followed what these lead to. That took 15
inspections, with the same results and the compilers for i686.

| Compiler | Sandboxes | Other elements that it uses |
| --- | --- | --- |
| Seed | 9 | |
| `gcc-stage1`, before there is a C library | 1 | Seed, its Zstandard, `binutils-stage1` |
| `gcc-stage1` | 1 | The same, `bootstrap/glibc`, `linux-headers` |
| `gcc-stage2` | 3 | The same |
| `bootstrap/gcc` | 1 | Binutils, elfutils, glibc, `linux-headers`, `zlib-ng`, Zstandard |
| `components/gcc` | 8 | The same, `components/gcc-libs` |
| Seed for i686 | 1 | |
| `gcc-stage1` for i686, before there is a C library | 1 | Those of the junction, like above |

Each file has a known element, and each toolchain has the same files in all of its sandboxes.
Compared to the eleven names that `stages.bzl` had:

- **Not needed:** GMP, MPFR, MPC and ISL, and `symlinks`. GCC runs in sandboxes that don't
  have GMP. These names are the reason for most of the 22 sets.
- **Missing:** elfutils, of which the last two compilers use a library.
- **A duplicate:** the seed for i686 has the same files as the other one, so both can use one
  toolchain. This is an example of the second way to converge.
- **Several for one compiler:** `gcc-stage1` gets a C library in its sysroot after its first
  use. Neither can link C++, as there is no library for that yet. One sandbox with
  `gcc-stage2` has another `libgcc_s`.
- **Two at once:** all 5 sandboxes with a cross compiler have that of the seed as well, so a
  toolchain for programs that run during the build is there.

### What the rules use

Bazel has to know toolchains before anything runs. So `update_toolchains.py` writes them to
`toolchains.bzl`, as for `needed.json`. It inspects a few elements, then those that build what
these compilers consist of, and so on. That finds all compilers that build each other. For each
element, the rules take the last toolchain of which everything is in its sandbox. They fail
if a compiler is there without all that it needs, as the file is outdated then.

A part of a compiler can have three roles, which the file tells apart:

- **Drivers**, which make it a compiler.
- **What any program uses** without asking for it, such as the C library and its headers.
  Converted targets get these from the toolchain, so don't depend on the element.
- **Programs that the driver runs**, such as those of Binutils. If an element uses headers of
  that element, it does depend on it.

Others only have libraries that the compiler itself runs with, such as Zstandard. Elements that
use these depend on them, like on any other.

## Converge

There are three ways in which toolchains can be the same, each with another answer:

| The same | Known | Answer |
| --- | --- | --- |
| Elements, at the same paths | Before the build | One `cc_toolchain()`: 22 become 9 |
| Files, from other elements | After building them | Use the first. Record it in the file, and have an action check it |
| Sources, built by another compiler | Before the build | One set of targets, with the stage as setting |

`recognize-toolchain converge` does the first and the second. For the latter, the rules don't
have an action that checks it yet. That leaves 8 compilers for freedesktop-sdk.

**The same files.** Actions only have the same key if the paths are the same too. Toolchains
of two stages have a repository each, so compiling something with either is never a cache hit,
not even if both are identical. So elements of both stages use one, as those with either seed.

GCC checks its own build this way: the compilers of the second and third stage have to be
the same. Here `bootstrap/gcc` and `gcc-base` have the same sources, prefix and `--host`, but
not the same `--build`, and one runs `autoreconf` differently. GCC includes its configure
options in some programs, so at least those differ. Whether the others do, is to be measured.

**The same sources.** This is what the `llvm` module does. It isn't only for compilers: 50
projects of freedesktop-sdk are built more than once, by 121 elements, not counting those for
i686. GCC is built 5 times, Binutils 3 times, M4 and Perl twice. One set of targets saves
conversions, not compilation: another compiler or option is another action. Options such as
the prefix differ too, so what is shared are the targets, with settings for the differences.

## Cross compiling

The compilers in `/cross` of freedesktop-sdk are cross compilers. They run in the seed, and
compile for the new system in `/cross-installation`. Both are x86_64, but `configure` gets
different values for `--build` and `--host`, so it doesn't run what it compiles. The junction
for i686 has another architecture as target. Other projects may only have a cross compiler,
for a device.

A cross compiler has two sets of libraries: those that it runs with, and those of its target.
`inspect` keeps these apart, and has for each toolchain:

- **`exec_cpu` and `target_cpu`**, from the headers of the compiler and of what it compiles.
  These are the values for `exec_compatible_with` and `target_compatible_with`.
- **`sysroot`**, which most cross compilers have built in. Libraries of the target are only
  looked up in there. If both architectures are the same, those of the system would be
  mistaken for these.
- **`options`** that select a target. A single Clang compiles for any target with
  `--target=`, and GCC can have `-m32`. The same program thus can be several toolchains.

This has been tried with GCC for aarch64, Clang for aarch64 and riscv64, and GCC with a
sysroot for the same architecture.

What the rules in `bonanza/` lack:

- **Platforms.** Only x86_64 and the stages exist, and the compiler for i686 is a stage, though
  `toolchains.bzl` has its architecture. An element should get
  a target platform from its toolchain, with the stage in addition to that.
- **Programs that run during the build.** Bazel compiles these for the execution platform, so
  that needs a toolchain too. These are the 4 elements above. If the architectures differ, a
  program for the target can't run at all.
- **Whole builds for another architecture**, without a cross compiler. This needs workers of
  that architecture, or emulation.

Conversions can run on any architecture that has the cross compiler. The same goes for
actions, so a project for aarch64 can use the workers for x86_64.

## Modules of the Bazel Central Registry

These should follow from the same knowledge, rather than from a list of elements. A
recognizer can offer a module for a part of a toolchain, if its version is the same and a
project allows it. This is for later, as it changes what gets built.

## Order

1. Compare `bootstrap/gcc` with `gcc-base` file by file, to see what convergence can give.
2. Platforms for targets, and a toolchain for programs that only run during the build. The
   junction for i686 can test this.
3. Toolchains from converted targets, with GCC's libraries as a stage.
4. Rust and Go.
