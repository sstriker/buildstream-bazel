package source

import (
	"archive/tar"
	"archive/zip"
	"bufio"
	"bytes"
	"compress/bzip2"
	"compress/gzip"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"

	"github.com/ulikunitz/xz"
	"github.com/ulikunitz/xz/lzma"
	"golang.org/x/text/encoding/charmap"

	"github.com/sstriker/buildstream-bazel/internal/bstbuild/artifact"
)

// decompress returns the contents of an archive, whichever format that has.
func decompress(file io.Reader) (io.Reader, error) {
	input := bufio.NewReaderSize(file, 1<<20)
	magic, err := input.Peek(6)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	switch {
	case bytes.HasPrefix(magic, []byte("\x1f\x8b")):
		return gzip.NewReader(input)
	case bytes.HasPrefix(magic, []byte("BZh")):
		return bzip2.NewReader(input), nil
	case bytes.HasPrefix(magic, []byte("\xfd7zXZ\x00")):
		return xz.NewReader(input)
	case bytes.HasPrefix(magic, []byte("LZIP")):
		return newLzipReader(input)
	}
	return input, nil
}

// newLzipReader returns the contents of all members of an lzip file. Those are
// LZMA with another header, and a checksum and sizes after it.
func newLzipReader(input io.Reader) (io.Reader, error) {
	const headerSize, trailerSize = 6, 20
	data, err := io.ReadAll(input)
	if err != nil {
		return nil, err
	}
	var members []io.Reader
	for len(data) > 0 {
		if len(data) < headerSize+trailerSize || !bytes.HasPrefix(data, []byte("LZIP")) {
			return nil, errors.New("not an lzip file")
		}
		// Only the trailer has the size of a member, so start at the last one.
		size := binary.LittleEndian.Uint64(data[len(data)-8:])
		if size < headerSize+trailerSize || size > uint64(len(data)) {
			return nil, errors.New("the lzip file is damaged")
		}
		member := data[uint64(len(data))-size:]
		data = data[:uint64(len(data))-size]
		dictionary := uint32(1) << (member[5] & 31)
		dictionary -= dictionary >> 4 * uint32(member[5]>>5)
		header := []byte{2*45 + 3}
		header = binary.LittleEndian.AppendUint32(header, dictionary)
		header = binary.LittleEndian.AppendUint64(header, ^uint64(0))
		reader, err := lzma.NewReader(io.MultiReader(bytes.NewReader(header), bytes.NewReader(member[headerSize:len(member)-trailerSize])))
		if err != nil {
			return nil, err
		}
		members = append(members, reader)
	}
	slices.Reverse(members)
	return io.MultiReader(members...), nil
}

// openTar returns the decompressed contents of an archive as a file, as these
// have to be read twice.
func openTar(archive string) (*os.File, error) {
	file, err := os.Open(archive)
	if err != nil {
		return nil, err
	}
	input, err := decompress(file)
	if err != nil {
		file.Close()
		return nil, fmt.Errorf("%s: %w", archive, err)
	}
	if _, plain := input.(*bufio.Reader); plain {
		return file, nil
	}
	defer file.Close()
	output, err := os.CreateTemp(".", "archive-")
	if err != nil {
		return nil, err
	}
	_, err = io.Copy(output, input)
	if err = errors.Join(err, os.Remove(output.Name())); err != nil {
		output.Close()
		return nil, fmt.Errorf("%s: %w", archive, err)
	}
	return output, nil
}

// readTar calls a function for each member of an archive.
func readTar(file *os.File, visit func(*tar.Header, io.Reader) error) error {
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return err
	}
	reader := tar.NewReader(bufio.NewReaderSize(file, 1<<20))
	for {
		header, err := reader.Next()
		if errors.Is(err, io.EOF) {
			return nil
		} else if err != nil {
			return err
		}
		if err := visit(header, reader); err != nil {
			return fmt.Errorf("%s: %w", header.Name, err)
		}
	}
}

func memberName(name string) string {
	return strings.TrimRight(strings.TrimPrefix(name, "./"), "/")
}

// fnmatch is equivalent to fnmatch.fnmatchcase() of Python.
func fnmatch(name, pattern string) (bool, error) {
	var expression strings.Builder
	for rest := pattern; rest != ""; {
		end := strings.IndexByte(rest[min(2, len(rest)):], ']') + 2
		switch {
		case rest[0] == '*':
			expression.WriteString(".*")
		case rest[0] == '?':
			expression.WriteString(".")
		case rest[0] == '[' && end >= 2:
			expression.WriteString(strings.Replace(rest[:end+1], "[!", "[^", 1))
			rest = rest[end:]
		default:
			expression.WriteString(regexp.QuoteMeta(rest[:1]))
		}
		rest = rest[1:]
	}
	compiled, err := regexp.Compile(`(?s)\A(?:` + expression.String() + `)\z`)
	return err == nil && compiled.MatchString(name), err
}

// baseDirectory returns the directory of an archive to extract, with a slash.
// If pattern is nil, that is the directory that everything is in, if any.
func baseDirectory(archive *os.File, pattern *string) (string, error) {
	var names []string
	if err := readTar(archive, func(h *tar.Header, _ io.Reader) error {
		if name := memberName(h.Name); name != "." && name != "" {
			names = append(names, name)
		}
		return nil
	}); err != nil {
		return "", err
	}
	if pattern == nil {
		pattern = new(string)
		if !hasFiles(names) {
			*pattern = "*"
		}
	}
	if *pattern == "" {
		return "", nil
	}
	return matchingDirectory(names, *pattern)
}

// hasFiles returns whether files are next to anything but a single directory.
func hasFiles(names []string) bool {
	top := map[string]bool{}
	for _, name := range names {
		if directory, _, ok := strings.Cut(name, "/"); ok {
			top[directory] = true
		}
	}
	return len(top) != 1 && slices.ContainsFunc(names, func(name string) bool {
		return !strings.Contains(name, "/") && !top[name]
	})
}

func matchingDirectory(names []string, pattern string) (string, error) {
	depth := strings.Count(pattern, "/") + 1
	var candidates []string
	for _, name := range names {
		parts := strings.Split(name, "/")
		candidates = append(candidates, strings.Join(parts[:min(depth, len(parts))], "/"))
	}
	slices.Sort(candidates)
	for _, name := range slices.Compact(candidates) {
		if ok, err := fnmatch(name, pattern); err != nil {
			return "", err
		} else if ok {
			return name + "/", nil
		}
	}
	return "", fmt.Errorf("there is no directory %s", pattern)
}

// inside returns the actual path of a member, of which the directory exists
// afterwards. It fails for those that are elsewhere.
func inside(destination, name string) (string, error) {
	clean := path.Clean("/" + name)
	if clean == "/" {
		return destination, nil
	}
	if slices.Contains(strings.Split(name, "/"), "..") {
		return "", errors.New("the path refers to a parent directory")
	}
	parent := destination + path.Dir(clean)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return "", err
	}
	// Symlinks that precede it can lead elsewhere too.
	actual, err := filepath.EvalSymlinks(parent)
	if err != nil {
		return "", err
	}
	root, err := filepath.EvalSymlinks(destination)
	if err != nil {
		return "", err
	}
	if actual != root && !strings.HasPrefix(actual, root+"/") {
		return "", errors.New("the path is outside of the archive")
	}
	return destination + clean, nil
}

func writeFile(full string, content io.Reader, executable bool) error {
	if err := os.Remove(full); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	mode := fs.FileMode(0o644)
	if executable {
		mode = 0o755
	}
	file, err := os.OpenFile(full, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	_, err = io.Copy(file, content)
	return errors.Join(err, file.Close())
}

// extract creates a member of an archive, given its name and that of what it
// links to without the prefix of the archive.
func extract(destination, name, link string, header *tar.Header, content io.Reader) error {
	full, err := inside(destination, name)
	if err != nil {
		return err
	}
	switch header.Typeflag {
	case tar.TypeDir:
		if artifact.IsDirectory(full) {
			return nil
		}
		return os.Mkdir(full, 0o755)
	case tar.TypeSymlink:
		if err := os.Remove(full); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		return os.Symlink(link, full)
	case tar.TypeLink:
		target, err := inside(destination, link)
		if err != nil {
			return err
		}
		if err := os.Remove(full); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		return os.Link(target, full)
	case tar.TypeFifo:
		return syscall.Mkfifo(full, 0o644)
	case tar.TypeChar, tar.TypeBlock, tar.TypeXGlobalHeader:
		// Devices need privileges, and don't matter for builds.
		return nil
	}
	return writeFile(full, content, header.Mode&0o100 != 0)
}

// Unpack extracts a tar file, without the directory that everything is in. If
// it isn't known whether there is such a directory, pattern must be nil.
func Unpack(archive, destination string, pattern *string, exclude []string) error {
	file, err := openTar(archive)
	if err != nil {
		return err
	}
	defer file.Close()
	if err := unpack(file, destination, pattern, exclude); err != nil {
		return fmt.Errorf("%s: %w", archive, err)
	}
	return nil
}

func unpack(file *os.File, destination string, pattern *string, exclude []string) error {
	prefix := ""
	if pattern == nil || *pattern != "" {
		var err error
		if prefix, err = baseDirectory(file, pattern); err != nil {
			return err
		}
	}
	var excluded []*regexp.Regexp
	for _, glob := range exclude {
		expression, err := regexp.Compile(`\A` + artifact.GlobToRegexp(glob) + `\z`)
		if err != nil {
			return err
		}
		excluded = append(excluded, expression)
	}
	return readTar(file, func(header *tar.Header, content io.Reader) error {
		name, ok := strings.CutPrefix(memberName(header.Name), prefix)
		if !ok || name == "" || name == "." || slices.ContainsFunc(excluded, func(e *regexp.Regexp) bool {
			return e.MatchString(name)
		}) {
			return nil
		}
		link := header.Linkname
		if header.Typeflag == tar.TypeLink {
			link = strings.TrimPrefix(memberName(link), prefix)
		}
		return extract(destination, name, link, header, content)
	})
}

const zipCreatorUnix = 3

// zipName returns the name of a member as UTF-8.
func zipName(file *zip.File) (string, error) {
	if !file.NonUTF8 {
		return file.Name, nil
	}
	return charmap.CodePage437.NewDecoder().String(file.Name)
}

// Unzip extracts the members of a zip file with a prefix, without that. It
// optionally creates symlinks and executable files.
func Unzip(archive, destination, prefix string, attributes bool) error {
	reader, err := zip.OpenReader(archive)
	if err != nil {
		return fmt.Errorf("%s: %w", archive, err)
	}
	defer reader.Close()
	if err := os.MkdirAll(destination, 0o755); err != nil {
		return err
	}
	for _, file := range reader.File {
		name, err := zipName(file)
		if err != nil {
			return err
		}
		name, ok := strings.CutPrefix(name, prefix)
		if !ok || name == "" {
			continue
		}
		if err := unzipMember(destination, name, file, attributes); err != nil {
			return fmt.Errorf("%s: %s: %w", archive, name, err)
		}
	}
	return nil
}

func unzipMember(destination, name string, file *zip.File, attributes bool) error {
	full, err := inside(destination, strings.TrimSuffix(name, "/"))
	if err != nil {
		return err
	}
	if strings.HasSuffix(name, "/") {
		return os.MkdirAll(full, 0o755)
	}
	content, err := file.Open()
	if err != nil {
		return err
	}
	defer content.Close()
	mode := uint32(0)
	if attributes && file.CreatorVersion>>8 == zipCreatorUnix {
		mode = file.ExternalAttrs >> 16
	}
	if mode&syscall.S_IFMT == syscall.S_IFLNK {
		target, err := io.ReadAll(content)
		if err != nil {
			return err
		}
		return os.Symlink(string(target), full)
	}
	return writeFile(full, content, mode&0o500 == 0o500)
}

// zipDirectory returns the first directory of a zip file that matches a
// pattern, with a slash.
func zipDirectory(archive, pattern string) (string, error) {
	reader, err := zip.OpenReader(archive)
	if err != nil {
		return "", fmt.Errorf("%s: %w", archive, err)
	}
	defer reader.Close()
	var names []string
	for _, file := range reader.File {
		name, err := zipName(file)
		if err != nil {
			return "", err
		}
		names = append(names, strings.SplitN(name, "/", 2)[0])
	}
	directory, err := matchingDirectory(names, pattern)
	if err != nil {
		return "", fmt.Errorf("%s: %w", archive, err)
	}
	return directory, nil
}
