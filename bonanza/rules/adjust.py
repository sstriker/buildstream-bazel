"""Adjusts projects and the BUILD files that converters write to Bonanza."""

import ast
import os
import re

# A project's own Bazel support would conflict with the converter's output.
FOREIGN = {
    "BUILD", "BUILD.bazel", "WORKSPACE", "WORKSPACE.bazel", "MODULE.bazel",
    "MODULE.bazel.lock", "REPO.bazel", ".bazelignore", ".bazelrc", ".bazelversion",
}


def delete_build_files(root):
    for directory, _, files in os.walk(root):
        for name in FOREIGN.intersection(files):
            os.unlink(os.path.join(directory, name))


# What the shell of the worker provides, if only to run genrule-setup.sh.
BASIC_COMMANDS = {
    "bash", "cat", "chmod", "cp", "echo", "env", "false", "ln", "mkdir", "mktemp", "mv", "printf",
    "rm", "sed", "sh", "test", "touch", "true",
}


def add_to(lines, begin, end, attribute, labels):
    """Extends an attribute, that a list of strings is the value of."""
    entries = "".join('        "%s",\n' % label for label in labels)
    for i in range(begin, end):
        single = re.fullmatch(r"    %s = \[(.+)\],(  #.*)?\n" % attribute, lines[i])
        if single:
            lines[i] = "    %s = [\n        %s,\n%s    ],%s\n" % (attribute, single[1], entries, single[2] or "")
            return
        if lines[i] == "    %s = [\n" % attribute:
            lines[i] += entries
            return
    lines[end - 1] += "    %s = [\n%s    ],\n" % (attribute, entries)


def use_rootfs(lines):
    """Runs the programs of genrules inside of the rootfs, instead of those of the worker."""
    begin = 0
    for i, line in enumerate(lines):
        if line == "genrule(\n":
            begin = i
        command = re.match(r'    cmd = "([a-z][\w.+-]*) ', line)
        if (not command or command[1] in BASIC_COMMANDS
                or not os.path.exists("/usr/bin/" + command[1])
                or re.search(r"\$(<|\(SRCS\))", line)):
            continue
        lines[i] = line.replace(command[1], "$(execpath @ubuntu_rootfs//:enter.sh) " + command[1], 1)
        end = next(j for j in range(i, len(lines)) if lines[j].startswith(")"))
        add_to(lines, begin, end, "tools", ["@ubuntu_rootfs//:enter.sh"])
        # Not in tools, as Bonanza wants these to be executable.
        add_to(lines, begin, end, "srcs", ["@ubuntu_rootfs//:rootfs"])


# Crates that only help build scripts to ask or run the compiler.
COMPILER_CRATES = re.compile(r"(autocfg|cc|cfg_aliases|find_msvc_tools|rustc_version|rustversion|semver|shlex|version_check|vcpkg)([-_.].*)?")


def write_headers(lines, directory):
    """Creates headers that rules only write the content of.

    Code can include these relative to its own directory, which doesn't exist
    among the outputs of actions."""
    begin = 0
    for i, line in enumerate(lines):
        if re.match(r"\w+\(\n", line):
            begin = i
        elif line.startswith(")") and lines[begin] == "write_file(\n":
            try:
                call = ast.parse("".join(lines[begin:i + 1])).body[0].value
                rule = {k.arg: ast.literal_eval(k.value) for k in call.keywords}
            except ValueError:
                continue  # it depends on the configuration
            path = os.path.join(directory, rule["out"])
            if not path.endswith((".h", ".hh", ".hpp")) or rule.get("is_executable") or os.path.exists(path):
                continue
            os.makedirs(os.path.dirname(path), exist_ok=True)
            with open(path, "w", encoding="utf-8") as f:
                f.write("\n".join(rule["content"]))
            text = "exports_files([\"%s\"])\n" % rule["out"]
            if rule["name"] != rule["out"]:
                text += "\nfilegroup(\n    name = \"%s\",\n    srcs = [\"%s\"],\n    visibility = [\"//visibility:public\"],\n)\n" % (rule["name"], rule["out"])
            lines[begin:i + 1] = [text] + [""] * (i - begin)


def use_sandbox(lines, repository):
    """Runs programs that generate code in the sandbox of the element."""
    enter, files = "@%s//:enter.sh" % repository, "@%s//:files" % repository
    begin = 0
    for i, line in enumerate(lines):
        if re.match(r"\w+\(\n", line):
            begin = i
        elif not line.startswith(")"):
            continue
        elif lines[begin] == "genrule(\n":
            command = next(j for j in range(begin, i) if lines[j].startswith("    cmd = "))
            text = re.fullmatch(r'    cmd = "((?:[^"\\]|\\.)*)",\n', lines[command])
            if not text:
                raise ValueError("Unexpected format of a command: " + lines[command])
            program = re.match(r"[\w.+-]+(?= )", text[1])
            if program and program[0] in BASIC_COMMANDS - {"env", "sh", "bash"} and not re.search(r"[;&|`]|\$\$\(", text[1]):
                continue
            # What gets added to srcs isn't for the command.
            cmd = text[1]
            if re.search(r"\$(<|\(SRCS\)|\(<\))", cmd):
                srcs = re.search(r"^    srcs = \[(.*?)\]", "".join(lines[begin:i]), re.M | re.S)
                names = re.findall(r'"([^"]+)"', srcs[1]) if srcs else []
                cmd = re.sub(r"\$(<|\(SRCS\)|\(<\))", lambda _: " ".join("$(execpaths %s)" % name for name in names), cmd)
            lines[command] = "    cmd = \"$(execpath %s) /bin/sh -e -c '%s'\",\n" % (enter, cmd.replace("'", "'\\\\''"))
            add_to(lines, begin, i, "tools", [enter])
            # Not in tools, as Bonanza wants these to be executable.
            add_to(lines, begin, i, "srcs", [files])
        elif lines[begin] == "cargo_build_script(\n":
            rule = "".join(lines[begin:i])
            deps = re.search(r"^    deps = \[(.*?)\]", rule, re.M | re.S)
            names = re.findall(r'[/:]([^/:"]+)"', deps[1]) if deps else []
            if all(COMPILER_CRATES.fullmatch(name) for name in names):
                continue
            set_variable(lines, begin, i, "build_script_env", "CARGO_BUILD_SCRIPT_WRAPPER", "$(execpath %s)" % enter)
            add_to(lines, begin, i, "tools", [enter, files])


def set_variable(lines, begin, end, attribute, name, value):
    """Extends an attribute, that a dictionary is the value of."""
    entry = '        "%s": "%s",\n' % (name, value)
    for i in range(begin, end):
        single = re.fullmatch(r"    %s = \{(.+)\},\n" % attribute, lines[i])
        if single:
            lines[i] = "    %s = {\n        %s,\n%s    },\n" % (attribute, single[1], entry)
            return
        if lines[i] == "    %s = {\n" % attribute:
            lines[i] += entry
            return
    lines[end - 1] += "    %s = {\n%s    },\n" % (attribute, entry)
