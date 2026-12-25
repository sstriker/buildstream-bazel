"""Adjusts projects and the BUILD files that converters write to Bonanza."""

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
