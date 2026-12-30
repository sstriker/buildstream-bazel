package recognize

import (
	"debug/elf"
	"encoding/binary"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// addNeededLibraries adds what the programs and libraries of the toolchain need to
// run. Those that only get linked to are among these, which does no harm: what
// needs them does so when it runs.
//
// The programs run here, but the libraries are for the target. With a sysroot, that
// is where theirs are, even if this system has the same ones.
func (i *inspection) addNeededLibraries() error {
	runs := map[string]bool{}
	for _, paths := range []map[string]string{i.toolchain.Drivers, i.toolchain.Programs} {
		for _, path := range paths {
			runs[final(path)] = true
		}
	}
	for _, file := range slices.Sorted(maps.Keys(i.files)) {
		root := i.toolchain.Sysroot
		if runs[file] {
			root = ""
		}
		if err := i.addNeeded(file, root); err != nil {
			return err
		}
	}
	return nil
}

func (i *inspection) addNeeded(path, root string) error {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return err
	}
	file, err := elf.Open(path)
	if err != nil {
		return nil // Not a program.
	}
	defer file.Close()
	for _, program := range file.Progs {
		if program.Type == elf.PT_INTERP {
			name := make([]byte, program.Filesz)
			if _, err := program.ReadAt(name, 0); err == nil {
				path := root + strings.TrimRight(string(name), "\x00")
				i.addLinks(path)
				i.add(path)
			}
		}
	}
	libraries, _ := file.ImportedLibraries()
	directories := searchPath(file, path, root)
	for _, library := range libraries {
		found := locate(library, directories, file)
		if found == "" || i.files[found] {
			continue
		}
		i.add(found)
		if resolved, err := filepath.EvalSymlinks(found); err == nil {
			if err := i.addNeeded(resolved, root); err != nil {
				return err
			}
		}
	}
	return nil
}

// addLinks adds symbolic links among the directories of a path. Other files are known
// by their actual path, but programs have that of their interpreter built in, such as
// one in /lib64.
func (i *inspection) addLinks(path string) {
	for directory := filepath.Dir(path); directory != filepath.Dir(directory); directory = filepath.Dir(directory) {
		if info, err := os.Lstat(directory); err == nil && info.Mode()&os.ModeSymlink != 0 {
			i.files[clean(directory)] = true
		}
	}
}

// searchPath returns where the dynamic linker looks for libraries, if the root was
// another directory.
func searchPath(file *elf.File, path, root string) []string {
	var result []string
	for _, tag := range []elf.DynTag{elf.DT_RPATH, elf.DT_RUNPATH} {
		values, _ := file.DynString(tag)
		for _, value := range values {
			value = strings.NewReplacer("$ORIGIN", filepath.Dir(path), "${ORIGIN}", filepath.Dir(path)).Replace(value)
			result = append(result, filepath.SplitList(value)...)
		}
	}
	if root == "" {
		result = append(result, filepath.SplitList(os.Getenv("LD_LIBRARY_PATH"))...)
	}
	result = append(result, configured(root, "/etc/ld.so.conf", 0)...)
	for _, prefix := range []string{root + "/lib", root + "/usr/lib"} {
		result = append(result, prefix+"64", prefix)
		// For each architecture, such as x86_64-linux-gnu.
		matches, _ := filepath.Glob(prefix + "/*-linux-*")
		result = append(result, matches...)
	}
	return result
}

// configured returns the directories that a file like ld.so.conf has.
func configured(root, path string, depth int) []string {
	data, err := os.ReadFile(root + path)
	if err != nil || depth > 4 {
		return nil
	}
	var result []string
	for line := range strings.Lines(string(data)) {
		line, _, _ = strings.Cut(strings.TrimSpace(line), "#")
		pattern, included := strings.CutPrefix(line, "include ")
		switch {
		case included:
			if !filepath.IsAbs(pattern) {
				pattern = filepath.Join(filepath.Dir(path), pattern)
			}
			files, _ := filepath.Glob(root + strings.TrimSpace(pattern))
			for _, file := range files {
				result = append(result, configured(root, strings.TrimPrefix(file, root), depth+1)...)
			}
		case strings.HasPrefix(line, "/"):
			result = append(result, root+strings.TrimSpace(line))
		}
	}
	return result
}

// locate finds a library for the same architecture as what needs it.
func locate(library string, directories []string, user *elf.File) string {
	if filepath.IsAbs(library) {
		return clean(library)
	}
	for _, directory := range directories {
		path := filepath.Join(directory, library)
		file, err := elf.Open(path)
		if err != nil {
			continue
		}
		file.Close()
		if file.Class == user.Class && file.Machine == user.Machine {
			return clean(path)
		}
	}
	return ""
}

// execCPU returns what the compiler runs on. The driver can be a script.
func (i *inspection) execCPU() string {
	for _, paths := range []map[string]string{i.toolchain.Drivers, i.toolchain.Programs} {
		for _, name := range slices.Sorted(maps.Keys(paths)) {
			if result := cpu(final(paths[name])); result != "" {
				return result
			}
		}
	}
	return ""
}

// cpus has the names of architectures that Bazel has another one for.
var cpus = map[elf.Machine]string{elf.EM_386: "x86_32", elf.EM_S390: "s390x"}

// cpu returns the architecture that an ELF file is for, or nothing for others.
func cpu(path string) string {
	file, err := elf.Open(path)
	if err != nil {
		return ""
	}
	defer file.Close()
	name, ok := cpus[file.Machine]
	switch {
	case ok:
	case file.Machine == elf.EM_RISCV && file.Class == elf.ELFCLASS64:
		name = "riscv64"
	case file.Machine == elf.EM_PPC64 && file.ByteOrder == binary.LittleEndian:
		name = "ppc64le"
	default:
		name = strings.ToLower(strings.TrimPrefix(file.Machine.String(), "EM_"))
	}
	return name
}
