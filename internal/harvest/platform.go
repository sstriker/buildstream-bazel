package harvest

import (
	"debug/elf"
	"io"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/sstriker/buildstream-bazel/internal/manifest"
)

// noConstraint is the platform of a file for a CPU or ABI that
// @platforms//cpu has no constraint_value for (x32, LoongArch).
const noConstraint = "none"

// configDirs returns the directories that may hold files that describe
// libraries: sub ("cmake", "pkgconfig") in each library directory, as a
// system with several ABIs has one per ABI, and in share/, for the ones
// that don't depend on the ABI. Those that are the same directory (lib64
// as a symlink to lib) are only returned once.
func (h *harvester) configDirs(sub string) []string {
	var out []string
	seen := map[string]bool{}
	for _, d := range append(append([]string{}, h.probeLibDirs()...), filepath.Join(h.prefix, "share")) {
		resolved, err := filepath.EvalSymlinks(filepath.Join(d, sub))
		if err != nil || seen[resolved] {
			continue
		}
		seen[resolved] = true
		out = append(out, filepath.Join(d, sub))
	}
	return out
}

// selectPlatforms records which platform each library and include directory of
// a row is for, if these aren't all for the same one: the wrapper then needs to
// choose, as linking the libraries of every ABI fails. The common case, of
// one ABI, stays unconditional. So does a file whose platform is unknown.
func (h *harvester) selectPlatforms() {
	for _, r := range h.rows {
		if r.aliasOf != "" || r.kind == manifest.KindExecutable {
			continue
		}
		links, includes, distinct := map[string]string{}, map[string]string{}, map[string]bool{}
		for _, lp := range r.linkPaths {
			if p := h.filePlatform(strings.TrimPrefix(lp, manifest.PrefixAnchor)); p != "" {
				links[lp], distinct[p] = p, true
			}
		}
		for _, inc := range r.includes {
			if p := h.includePlatform(inc); p != "" {
				includes[inc], distinct[p] = p, true
			}
		}
		if len(distinct) < 2 {
			continue
		}
		r.linkPaths = h.constrained(r, r.linkPaths, links)
		r.includes = h.constrained(r, r.includes, includes)
		r.linkPlatforms, r.includePlatforms = links, includes
	}
}

// constrained drops the paths that are for a platform that can't be selected
// from paths and platforms, as these would otherwise be used on all others.
func (h *harvester) constrained(r *row, paths []string, platforms map[string]string) []string {
	var kept []string
	for _, p := range paths {
		if platforms[p] == noConstraint {
			delete(platforms, p)
			h.warnf("%s: %s is for a platform without a constraint in @platforms//cpu; dropped", r.cmakeTarget, p)
			continue
		}
		kept = append(kept, p)
	}
	return kept
}

// filePlatform returns the constraint for the CPU of a library, given its path
// relative to the prefix, or "" if unknown. The file decides, as lib/ is for
// 32-bit libraries on some systems and for 64-bit ones on others. A linker
// script, or a symlink out of the tree, goes by the directory that it's in.
func (h *harvester) filePlatform(rel string) string {
	if p := h.readPlatform(rel); p != "" {
		return p
	}
	return h.dirPlatform(path.Dir(rel))
}

// includePlatform is filePlatform for an include directory: one below a library
// directory (lib64/glib-2.0/include) or named after an ABI
// (include/x86_64-linux-gnu) is for that ABI only.
func (h *harvester) includePlatform(rel string) string {
	for _, part := range strings.Split(rel, "/") {
		if p := tripletPlatform(part); p != "" {
			return p
		}
	}
	for _, d := range []string{"lib", "lib64", "lib32", "libx32"} {
		if strings.HasPrefix(rel, d+"/") {
			return h.dirPlatform(d)
		}
	}
	return ""
}

// dirPlatform returns the platform of a library directory: the one it's named
// after, or else that of the first library in it that tells.
func (h *harvester) dirPlatform(rel string) string {
	if p, ok := h.dirPlatforms[rel]; ok {
		return p
	}
	result := tripletPlatform(path.Base(rel))
	if result == "" {
		// ReadDir sorts by name, so the result is reproducible.
		entries, _ := os.ReadDir(filepath.Join(h.prefix, filepath.FromSlash(rel)))
		for _, e := range entries {
			if !e.IsDir() && manifest.ProvidedLibName(e.Name()) != "" {
				if result = h.readPlatform(path.Join(rel, e.Name())); result != "" {
					break
				}
			}
		}
	}
	if h.dirPlatforms == nil {
		h.dirPlatforms = map[string]string{}
	}
	h.dirPlatforms[rel] = result
	return result
}

// readPlatform reads the platform from an ELF library, or from the first ELF
// member of an archive. It returns "" for anything else.
func (h *harvester) readPlatform(rel string) string {
	// An absolute symlink would lead to a file of the system this runs on.
	resolved, err := filepath.EvalSymlinks(filepath.Join(h.prefix, filepath.FromSlash(rel)))
	if err != nil {
		return ""
	}
	if r, err := filepath.Rel(h.realPrefix, resolved); err != nil || r == ".." || strings.HasPrefix(r, "../") {
		return ""
	}
	f, err := os.Open(resolved)
	if err != nil {
		return ""
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return ""
	}
	if p := elfPlatform(f); p != "" {
		return p
	}
	return archivePlatform(f, info.Size())
}

// archivePlatform returns the platform of the first ELF member of an ar archive.
func archivePlatform(f io.ReaderAt, size int64) string {
	const magic, headerSize = "!<arch>\n", 60
	header := make([]byte, headerSize)
	if _, err := f.ReadAt(header[:len(magic)], 0); err != nil || string(header[:len(magic)]) != magic {
		return ""
	}
	for offset := int64(len(magic)); offset+headerSize <= size; {
		if _, err := f.ReadAt(header, offset); err != nil {
			return ""
		}
		length, err := strconv.ParseInt(strings.TrimSpace(string(header[48:58])), 10, 64)
		if err != nil || length < 0 || length > size {
			return ""
		}
		offset += headerSize
		// BSD archives have long names in front of the data.
		if name, ok := strings.CutPrefix(string(header[:16]), "#1/"); ok {
			if n, err := strconv.ParseInt(strings.TrimSpace(name), 10, 64); err == nil && n > 0 && n <= length {
				offset, length = offset+n, length-n
			}
		}
		if p := elfPlatform(io.NewSectionReader(f, offset, length)); p != "" {
			return p
		}
		// Members start at even offsets.
		offset += length
		offset += offset % 2
	}
	return ""
}

// elfPlatform returns the constraint for the CPU that an ELF file is for, or "".
// It only reads the start, as the rest of the file may be cut off or stripped.
func elfPlatform(f io.ReaderAt) string {
	ident := make([]byte, 20)
	if _, err := f.ReadAt(ident, 0); err != nil || string(ident[:4]) != elf.ELFMAG {
		return ""
	}
	is64, little := elf.Class(ident[elf.EI_CLASS]) == elf.ELFCLASS64, elf.Data(ident[elf.EI_DATA]) == elf.ELFDATA2LSB
	machine := elf.Machine(uint16(ident[18])<<8 | uint16(ident[19]))
	if little {
		machine = elf.Machine(uint16(ident[19])<<8 | uint16(ident[18]))
	}
	switch {
	case machine == elf.EM_X86_64 && is64:
		return cpu("x86_64")
	case machine == elf.EM_386:
		return cpu("x86_32")
	case machine == elf.EM_AARCH64 && is64:
		return cpu("aarch64")
	case machine == elf.EM_ARM:
		return cpu("armv7")
	case machine == elf.EM_RISCV && is64:
		return cpu("riscv64")
	case machine == elf.EM_RISCV:
		return cpu("riscv32")
	case machine == elf.EM_PPC64 && little:
		return cpu("ppc64le")
	case machine == elf.EM_PPC:
		return cpu("ppc32")
	case machine == elf.EM_S390 && is64:
		return cpu("s390x")
	}
	return noConstraint
}

// tripletPlatform returns the constraint for a directory that is named after an
// ABI, like x86_64-linux-gnu, or "" if name isn't such a name.
func tripletPlatform(name string) string {
	parts := strings.Split(name, "-")
	if len(parts) < 3 || parts[len(parts)-2] != "linux" {
		return ""
	}
	// The ABI can deviate from the CPU's own, as in x86_64-linux-gnux32.
	switch abi := parts[len(parts)-1]; abi {
	case "gnu", "musl", "gnueabi", "gnueabihf", "musleabi", "musleabihf":
	default:
		return noConstraint
	}
	switch arch := parts[0]; arch {
	case "i386", "i486", "i586", "i686":
		return cpu("x86_32")
	case "x86_64", "aarch64", "riscv32", "riscv64", "s390x":
		return cpu(arch)
	case "arm", "armv7", "armv7l", "armv7a":
		return cpu("armv7")
	case "powerpc64le", "ppc64le":
		return cpu("ppc64le")
	}
	return noConstraint
}

func cpu(name string) string {
	return "@platforms//cpu:" + name
}
