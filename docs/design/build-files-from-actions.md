# BUILD files from actions: the gap, and a proposal

Status: a proposal for Bonanza. Nothing of it is implemented, apart from the parts that
[What exists](#what-exists) lists.

The goal is to run one command on a BuildStream project, and to get a build in which each
library and program is a target and each file compiles by itself. An edit then repeats little, and
others who use the same cluster get cache hits. This has one gap left.

## The gap

To write the BUILD file of an element, a conversion has to run programs, such as its
`configure` script, Perl or Flex. Other elements build these programs. So:

1. a BUILD file depends on a conversion,
2. which depends on programs,
3. which are outputs of targets,
4. which BUILD files of other elements declare.

There is no cycle in that, as it ends at what the project downloads. But steps 1 and 3 are in
different phases. A repository can provide BUILD files, and only actions can use the output
of targets. Nothing leads from an action back to a repository.

Bazel can't have this, as it loads packages before it runs actions. In Bonanza, both are
values of the same graph, which evaluates what is needed when it is needed. It just has no
function for it.

Without that, each way to convert a project lacks something:

| | One command | No whole builds | A target per library | Compiles everything once |
|---|---|---|---|---|
| Repository rules that build tools as a whole (`@converted_sdk`) | yes | **no** | yes | **no** |
| Repository rules that build tools in small steps | yes | yes | yes | **no** |
| Conversions as actions (`@action_sdk`) | yes | yes | **no** | yes |
| [Stored BUILD files](conversions-as-actions.md#stored-build-files) | **no** | yes | yes |**no** |
| [This proposal](#proposal-a-repository-that-is-the-output-of-a-target) | yes | yes | yes | yes, see [Configuration](#configuration) |

## `repository_ctx.build()`

The obvious function is one for repository rules that builds targets, and returns the paths
of their outputs. It is enough, but allows far more than this needs:

- **Any target, at any moment.** Labels can be computed, for example from the output of an
  earlier call. What a repository depends on is only known once it has been evaluated.
- **Any use of the output.** A rule can run what it built, outside of any action. That makes
  repository rules a second way to write actions, without declared inputs and outputs.
- **Everywhere.** Any module that has a repository rule can make loading a package build
  something, without its users noticing.

## Proposal: a repository that is the output of a target

```python
output_repository(
    name = "description_components_jq",
    target = "@described_sdk//components/jq:description",
)
```

The target has to have a single output, which is a directory. Its contents are the contents of
the repository. There is no implementation function, so nothing else can happen.

This is what "refer to the BUILD file by label" comes down to. The label is that of the action's
output, and the repository is what gives it a place that packages can be loaded from.

| | `build()` | `output_repository()` |
|---|---|---|
| What gets built | Whatever the function asks for | One target, that the declaration names |
| Known before anything runs | No | Yes, so tools can list all of these |
| Output can lead to further requests | Yes | No |
| Commands that run | Any, in the repository rule | None. All work is in actions |
| Times that loading waits for actions | No limit | At most once per declared repository |

Module extensions declare these, like any other repository. An extension gets evaluated before
there are any targets, so the set of repositories can't depend on what gets built.

### Use by conversions

`described_element()` already is an action that yields such a directory. So for each element:

```
sources of jq ─┐
               ├─> conversion ─> output_repository ─> cc_library(), cc_binary() ─> artifact of jq
artifact of flex ┘   (action)                                  (actions)
```

The artifact of flex comes from its own converted targets, in the same way. So the program
that a conversion runs is the one that `@converted_sdk//components/flex` builds, rather than a
second one.

### Configuration

A repository is the same for all configurations, so its target needs a fixed one: that with the
default of each build setting. A build that changes such a setting, for example with `--copt`,
compiles tools once for conversions and once for itself. Others compile everything once. This
is also what `build()` would have to do.

### Cycles

A repository can't depend on itself, and Bonanza reports that as a cyclic dependency. Two cases
need attention:

- **Toolchains.** Building any target that needs a toolchain first loads all packages with
  registered ones. So `toolchain()` declarations have to be in ordinary repositories. What they
  refer to only gets loaded if it is selected, so that can be in an `output_repository()`.
- **Compilers.** GCC needs a compiler to be converted. Projects start from one that they
  download, so each stage only depends on the one before.

### What it doesn't solve

Loading a package can still start a build. `bazel query` of a converted element runs its
conversion, and a failed action shows up as a package that can't be loaded. Repository rules
that convert already have this, as these run for the same query.

Nix has the same feature, by the name of import from derivation. It is known for making
evaluation wait for builds, so Nix has an option to disallow it, and Nixpkgs doesn't use it. A
similar flag would suit Bonanza, so that projects can rule this out.

## What exists

- **The conversion as an action, and rules that read its output.** With plain Bazel, a tool stores
  what the actions yield. For eight small elements, this needs no whole builds, and the
  BUILD files are the same as those of repository rules. An `output_repository()` would have
  the same directory as what is stored.
- **`repository_ctx.build()`**, on a branch of a fork, as an experiment. `output_repository()` can
  be a few lines of Starlark on top of that. That suffices to try the proposal, without having
  `build()` in the result.

What nobody tried yet: conversions whose tools come from converted targets instead of
`@action_sdk`, and compilers in such a repository.

## Alternatives

- **`repository_ctx.build()` with labels from attributes only.** This makes what gets built
  known in advance, but leaves rules free to run it. It is the choice if other projects turn
  out to need commands between the action and the repository. These can be actions as well, so
  there is no example of that yet.
- **A single generated BUILD file**, instead of a repository. It can't bring other files, like
  generated headers, and the package would have sources in one place and targets in another.
- **`map_directory()`.** Has an action per file, but no targets. It makes `@action_sdk` better,
  and doesn't close this gap.
- **Have the client download outputs**, and use stored BUILD files. This takes two commands.

## To decide

- Whether Bonanza should have a way from actions back to loading at all.
- If so, whether `output_repository()` is enough, or other users need `build()`.
- Whether it takes a flag to allow it, or one to disallow it.
