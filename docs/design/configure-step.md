# Configuring as a step of its own

Status: proposed. A prototype gave the numbers below. For how conversions work at the
moment, see [`bonanza/README.md`](../../bonanza/README.md#how-it-works).

## Why

A dry run runs all commands of an element that uses Autotools, so `configure` as well.
That is what takes most of its time, and it repeats whenever anything that the dry run
uses changes. Yet its result hardly ever does.

| Project | Dry run (CPU s) | With `configure` separate | `configure` itself | What remains if that is cached |
| --- | --- | --- | --- | --- |
| expat | 9.5 | 7.8 | 5.2 | 2.6 |
| jq | 22.1 | 17.1 | 12.4 | 4.7 |
| libevent | 21.4 | 18.7 | 11.9 | 6.8 |
| pcre2 | 9.0 | 7.6 | 4.1 | 3.5 |
| xz | 23.7 | 19.9 | 9.9 | 10.0 |

It is faster even if nothing is cached, as there is no need to trace `configure`.

Making it faster in other ways gains less. With the answers to all of its questions in
`config.cache`, that of xz still takes half the time. Checks for functions and headers
of the C library, which could be shared by all elements, are only 20% of it.

## How

BuildStream has separate `configure-commands`, `build-commands`, `install-commands` and
`strip-commands`. `resolve.py` puts these in one list. It should also state how many of
them configure. For 410 of the 415 elements of freedesktop-sdk that run `configure`, no
command also runs Make. The other five remain as they are.

1. `configure_sources_<element>` has the sources with only the contents of files that
   may be part of the build system, such as `configure`, `*.in`, `*.am` and `*.m4`.
   All others are empty, headers included.
2. `configured_<element>` runs the commands that configure, with the same interfaces of
   other elements as the dry run. It only has what these commands changed: 0.7 to
   1.2 MB, in 59 to 159 files.
3. `introspected_<element>` adds that to the narrowed sources, and runs the remaining
   commands as it does now. All files get the same modification time, so Make doesn't
   consider any of them outdated.

These are repository rules, like the other steps.

## What repeats when

| Edit | Now | Then |
| --- | --- | --- |
| Code, data of tests, documentation | Nothing | Nothing |
| Header of the project | All | All but `configure`, unless it reads that header |
| Code that the dry run turns out to need (a second or third attempt) | All | All but `configure` |
| The converter, the stand-ins or the tracer | All | All but `configure` |
| `configure.ac`, `Makefile.am` | All | All |
| Header that a dependency installs | All | All, see below |
| Compiler, C library | All | All |

## Risks

**Files that turn out to matter.** For the six projects that were traced (expat, flex,
jq, libevent, pcre2 and xz), `configure` reads 13 to 27 of 164 to 605 sources, and none
of these is a header. But others do: that of libffi copies `src/x86/ffitarget.h` to the
build directory, where code includes it. With an empty file, that would silently lead to
a wrong result, so this has to be noticed. That doesn't take ptrace, which is what makes
tracing slow: `build-tracer` already receives notifications of opened files, and could
do only that. The files that it finds get added for another attempt, as for dry runs.

**Compiled code that is part of the result.** If `configure` leaves any behind that the
build uses, the dry run wouldn't have a placeholder for it. Have the step fail in that
case, so the element gets converted as it is now.

**Changes elsewhere.** The result only has files below the build root. If the commands
change others, the same applies.

## Dependencies

An edit of a header that an element installs still repeats `configure` of all that use it,
as Bonanza looks at all files that a repository rule has access to. Of 285 to 531 system
files that `configure` opens, 143 to 234 are headers, mostly of the C library.
Two ways to improve this, to be decided separately:

- Give it interfaces in which headers have no comments. That is sound, and covers a part
  of the edits.
- Record which files it uses, and only provide these, like `needed.json` does for whole
  elements. As that can become outdated, it has to be noticed if one is missing.

## Verification

The prototype has all sources that a dry run has now, so headers aren't empty, and
doesn't use Bonanza. It installs the same files for all six projects that it was tried
for: expat, jq, libevent, libffi, pcre2 and xz. Build files are the same as well, except
that these no longer list headers which `configure` creates to test the compiler with,
and the one that it copies for libffi. Code doesn't include any of these.
