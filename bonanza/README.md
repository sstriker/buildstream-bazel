# Converting and building projects with Bonanza

This converts the projects of the [survey corpus](../docs/survey-corpus.md) and
builds the result, in one invocation of
[Bonanza](https://github.com/bonanzabuild/bonanza):

    bonanza_bazel build @corpus_zlib//... @corpus_vtk//...

Nothing is needed locally but the client. Fetching sources, compiling the
converter, running it, and building what it writes all happens on the workers.
[`freedesktop_sdk`](freedesktop_sdk) is a separate module, that builds
freedesktop-sdk without converting it.

- `rootfs` has a rootfs with a toolchain, assembled from a snapshot of Ubuntu's
  archive. Workers do not need to provide any programs but a shell.
- `sources` downloads the sources of elements of freedesktop-sdk.
- `rules` has the rules. `corpus.project()` declares a repository whose contents
  are the converted project. `corpus.install()` builds a project with CMake
  itself, for `find_package()` of other projects to find it during conversion.
  `elements.convert()` does the same for [elements of a BuildStream
  project](#elements-of-freedesktop-sdk).
- `MODULE.bazel` lists the projects. Flags are those of
  [`scripts/build-lens`](../scripts/build-lens).
- `patches` has changes that modules in the registry need for Bonanza.

To use another cluster, replace the public key in `BUILD.bazel` by the one of
its workers.

## Status

`@corpus_<name>//...` builds for these:

| Project | Version | |
| --- | --- | --- |
| abseil | 20260107.1 |  |
| boost-core | 1.90.0 |  |
| brotli | 1.2.0 |  |
| catch2 | 3.5.3 |  |
| cryptoauthlib | 3.8.0 |  |
| curl | 8.11.1 |  |
| eigen | 3.4.1 |  |
| fmt | 11.0.2 |  |
| glm | 1.0.1 |  |
| glog | 0.7.1 |  |
| googletest | 1.17.0 |  |
| grpc | 1.80.0 | uses the converted protobuf |
| libevent | 2.1.12 |  |
| libpng | 1.6.43 |  |
| libxml2 | 2.15.3 |  |
| llvm | 20.1.8 | only LLVM itself |
| mbedtls | 3.6.2 |  |
| nlohmann-json | 3.11.3 |  |
| openblas | 0.3.28 |  |
| openblas-clapack | 0.3.28 | LAPACK in C, without Fortran |
| protobuf | 6.31.1 |  |
| re2 | 2024-07-02 |  |
| sdl | 3.2.10 |  |
| spdlog | 1.14.1 |  |
| vtk | 9.4.2 |  |
| zlib | 1.3.1 |  |
| zstd | 1.5.7 |  |

Not green, or not included:

| Project | Reason |
| --- | --- |
| bde | The converter refuses it, as `configure` generates code. |
| buildbox | Not included. Needs to generate code using its own wrapper of `protoc`. |
| cutlass, cuda-samples | Not included. These need the CUDA toolkit, which `rootfs` lacks. |

Targets that CMake does not build by default have the `manual` tag, so `//...`
builds what `cmake --build` would. Among those are most tests of curl. Tests
that do get built are not run: Bonanza has no equivalent of `bazel test` yet.

## Elements of freedesktop-sdk

`elements.convert()` in `MODULE.bazel` lists elements of freedesktop-sdk that
get converted. Each becomes a repository, and depends on those of the others:

    bonanza_bazel build //smoke/elements:run

| Element | Kind | Converted by |
| --- | --- | --- |
| `bootstrap/bzip2.bst` | manual | `convert-element-trace` |
| `bootstrap/zlib-ng.bst` | autotools | `convert-element-trace` |
| `components/libpng.bst` | autotools | `convert-element-trace` |
| `components/brotli.bst` | cmake | `convert-element-cmake` |
| `components/_private/freetype-stage1.bst` | meson | `convert-element-meson` |

The target above runs a program that uses all of them, and fails if they don't
work.

With Bazel, [a separate project has to run the converters](../docs/architecture.md),
and [elements of which the build gets traced](../docs/design/rendezvous.md) need
that project to be built more than once. Here there is only one build graph.
Asking for FreeType's repository evaluates `bst_element()` for it on a worker,
which asks for the repositories of the elements that it depends on. Those
contain what these elements install, and labels of the converted libraries.

`rules/convert_element.py` runs on the worker. It uses the commands of elements
as they are, from `freedesktop_sdk/elements.json`. If these run CMake or Meson,
it passes the same options to the converter. Otherwise it runs all of them with
`build-tracer`, so these elements get built twice: once to find out how, and then
by the converted targets.

Differences with what BuildStream builds:

- The compiler, and dependencies that are not in the list, are those of
  `rootfs`. The ones of freedesktop-sdk itself are not used.
- Options in variables such as `CFLAGS` are up to the toolchain, so those that
  freedesktop-sdk uses for hardening are not applied.
- Libraries are static. Scripts that assign versions to symbols, and link time
  optimization, are left out.
- Dependents of FreeType see `ftoption.h` as it is in the sources, instead of the
  generated one that FreeType installs.
- Elements that use Meson can't have dependents yet.

## Differences between Bonanza and Bazel

The converter's output is meant for Bazel. `rules/convert.py` adjusts it where
Bonanza differs:

- Converted projects are external repositories. Commands that refer to files by
  their path in the main repository need the path of the external one.
- `BUILD.bazel` files can be 1 MiB at most. Lists move to `.bzl` files if one is
  larger, as is the case for VTK.
- `$(GENDIR)` does not exist. `$(BINDIR)` has the same value.
- `tools` of a `genrule()` have to be executable.
- Workers have few programs, so commands run in the rootfs if they need others.
- C++ code cannot be compiled by aspects, which `cc_proto_library()` does.
  Projects using protobuf depend on the converted one.
