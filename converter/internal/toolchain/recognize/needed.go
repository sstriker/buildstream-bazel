package recognize

import (
	"debug/elf"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// addNeededLibraries adds what the programs and libraries of the toolchain need to
// run. Those that only get linked to are among these, which does no harm: what
// needs them does so when it runs.
func (i *inspection) addNeededLibraries() error {
	var files []string
	for file := range i.files {
		files = append(files, file)
	}
	slices.Sort(files)
	for _, file := range files {
		if err := i.addNeeded(file); err != nil {
			return err
		}
	}
	return nil
}

func (i *inspection) addNeeded(path string) error {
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
				i.add(strings.TrimRight(string(name), "\x00"))
			}
		}
	}
	libraries, _ := file.ImportedLibraries()
	directories := searchPath(file, path)
	for _, library := range libraries {
		found := locate(library, directories, file)
		if found == "" || i.files[found] {
			continue
		}
		i.add(found)
		if resolved, err := filepath.EvalSymlinks(found); err == nil {
			if err := i.addNeeded(resolved); err != nil {
				return err
			}
		}
	}
	return nil
}

// searchPath returns where the dynamic linker looks for libraries.
func searchPath(file *elf.File, path string) []string {
	var result []string
	for _, tag := range []elf.DynTag{elf.DT_RPATH, elf.DT_RUNPATH} {
		values, _ := file.DynString(tag)
		for _, value := range values {
			value = strings.NewReplacer("$ORIGIN", filepath.Dir(path), "${ORIGIN}", filepath.Dir(path)).Replace(value)
			result = append(result, filepath.SplitList(value)...)
		}
	}
	result = append(result, filepath.SplitList(os.Getenv("LD_LIBRARY_PATH"))...)
	result = append(result, configured("/etc/ld.so.conf", 0)...)
	for _, prefix := range []string{"/lib", "/usr/lib"} {
		result = append(result, prefix+"64", prefix)
		// For each architecture, such as x86_64-linux-gnu.
		matches, _ := filepath.Glob(prefix + "/*-linux-*")
		result = append(result, matches...)
	}
	return result
}

// configured returns the directories that a file like ld.so.conf has.
func configured(path string, depth int) []string {
	data, err := os.ReadFile(path)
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
			files, _ := filepath.Glob(strings.TrimSpace(pattern))
			for _, file := range files {
				result = append(result, configured(file, depth+1)...)
			}
		case strings.HasPrefix(line, "/"):
			result = append(result, strings.TrimSpace(line))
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
