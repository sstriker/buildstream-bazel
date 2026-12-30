# Recognizing toolchains, and having these converge

Status: `recognize-toolchain` does what "Recognize" has for GCC and Clang, and the rules in
`bonanza/` do the first part of "Converge". The rest is a design.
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
small program, and adds what that uses to what the compiler tells.

**Paths aren't enough.** In freedesktop-sdk, two builds of GCC are at
`/cross/bin/x86_64-unknown-linux-gnu-gcc`, and two at `/usr/bin`, all of the same version.
Which element provides the files tells them apart.

**An element can have several.** Of 92 recorded elements that compile code, 4 use the
compiler that they are for, and that of the seed for programs that only run during the build.
Bazel has target and execution platforms for that. The rules only have the first of these.

For those 92 elements, what ran and which elements that was from gives the same 5 compilers
as the names did, without exceptions. The two others are for i686, which has no recordings.

### Results for freedesktop-sdk

On a cluster, a sandbox for each of 19 of the 22 sets has been inspected. A later run started at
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
- **A duplicate:** the seed for i686 has the same files as the other one, so both could use one
  toolchain. This is an example of the second way to converge.
- **Several for one compiler:** `gcc-stage1` gets a C library in its sysroot after its first
  use. Neither can link C++, as there is no library for that yet. One sandbox with
  `gcc-stage2` has another `libgcc_s`.
- **Two at once:** all 5 sandboxes with a cross compiler have that of the seed as well, so a
  toolchain for programs that run during the build is there.

### What the rules use

Bazel and Bonanza read the declarations of all toolchains before they choose one, but not what
these refer to. So the names have to be known up front, and nothing else. The rules use those
of elements: each one that builds something could give its name to a compiler.

What compiler an element uses gets known when something needs that:

1. `inspect-compiler` looks in the sandbox of the element for programs that have the name of a
   compiler. Those with a prefix, such as `x86_64-unknown-linux-gnu-gcc`, only count if the
   commands of the element or their environment mention that. If several are left, it is
   the one that gets built last. GCC goes before Clang, which is often there for its libraries.
2. It has `recognize-toolchain` inspect that one. Everything else in the sandbox can be there
   as an interface, so only what the compiler consists of has to be built.
3. Others can have the same elements in their sandbox. The first of these in the order of the
   build gives the name, if it turns out to have the same compiler.

As the order puts elements after the ones that they need, this never waits for an element that
waits for this one. For the 789 elements of freedesktop-sdk that build something, the choice in
the first step is the same as when a file listed all compilers, and in the last step the first
element is always the right one. This follows from `elements.json` and those earlier
inspections: only small projects have been built this way yet, with Bazel.

The first step goes by names, where a dry run or recording would tell what runs. But a dry run
already has to know whether the compiler has a C library.

A part of a compiler can have three roles, which the rules tell apart:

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
| Files, from other elements | After building them | Have the second be an alias of the first |
| Sources, built by another compiler | Before the build | One set of targets, with the stage as setting |

The rules do the first. The second isn't worth it now: converted targets have the name of their
repository in all paths, so elements never share what they compile, whatever their toolchain.
That leaves 9 compilers for freedesktop-sdk.

**The same files.** Actions only have the same key if the paths are the same too. Toolchains
of two stages have a repository each, so compiling something with either is never a cache hit,
not even if both are identical.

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
  its architecture is known. An element should get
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
