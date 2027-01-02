package dryrun

import (
	"archive/tar"
	"bufio"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/sstriker/buildstream-bazel/internal/bstbuild"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/artifact"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/elsewhere"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/units"
)

// The dry run that has the programs which an earlier one lacked runs the same commands, and would
// take longer than that one. Instead, it can continue: Make only does what it didn't get to. For
// that, the stand-in ends the commands of Make that need such a program, rather than have these
// find out that it doesn't work. The earlier dry run then writes an archive, with all files that
// commands changed and when that was. In this, names start with one of these directories.
//
// This only is possible if nothing but Make ran these commands, and if none of them change files
// elsewhere. Otherwise the archive is empty, and the other dry run starts from the beginning. It
// also does so if it turns out that Make didn't run the commands again. That could be as it
// ignores that one fails.

const (
	// statusFile has an unfinished.
	statusFile = "unfinished.json"
	// earlierDirectory has what build-tracer wrote.
	earlierDirectory = "earlier"
	// notContinued is the file that tells to start from the beginning instead.
	notContinued = "not_continued"
)

type unfinished struct {
	// Command is the index of the one that failed, of those that build the element.
	Command int `json:"command"`
	// Deleted has the names of sources that the commands deleted.
	Deleted []string `json:"deleted"`
}

// progress is what a dry run remembers to write an archive.
type progress struct {
	others *elsewhere.Files
	// before has the names of sources.
	before map[string]bool
	// failed is the index of the command that no others ran after, or -1.
	failed int
}

// watchProgress has to precede the first command.
func (d *dryRun) watchProgress() error {
	if d.Options.Programs == nil || d.Options.Programs.Unfinished == "" {
		return nil
	}
	d.progress = &progress{before: map[string]bool{}, failed: -1}
	if err := artifact.Walk(d.root, func(name string, entry fs.DirEntry) error {
		if !entry.IsDir() {
			d.progress.before[name] = true
		}
		return nil
	}); err != nil {
		return err
	}
	skipped := []string{"dev", "proc", "tmp"}
	for _, name := range []string{d.Element.BuildRoot, d.Element.InstallRoot} {
		directory, err := d.Stage.Directory(name)
		if err != nil {
			return err
		}
		skipped = append(skipped, directory)
	}
	var err error
	d.progress.others, err = elsewhere.List(d.Stage.Root, d.Directory+"/started", skipped...)
	return errors.Join(err, os.WriteFile(d.Directory+"/stop", nil, 0o644))
}

// canContinue returns why another dry run can't continue after this one, if so.
func (d *dryRun) canContinue(inspected []string) (string, error) {
	if d.progress.failed < 0 {
		return "no command failed, or others ran after that", nil
	}
	if len(inspected) > 0 {
		return "something has to tell what is in objects", nil
	}
	others, err := lines(d.Directory + "/state/" + units.NotStopped)
	if err != nil {
		return "", err
	}
	if len(others) > 0 {
		return "this isn't part of a command of Make: " + others[0], nil
	}
	changed, err := d.progress.others.Changed()
	if changed != "" {
		return "commands change " + changed, err
	}
	return "", err
}

// writeUnfinished writes the archive.
func (d *dryRun) writeUnfinished(inspected []string) error {
	if d.progress == nil {
		return nil
	}
	reason, err := d.canContinue(inspected)
	if err != nil {
		return err
	}
	if reason != "" {
		d.Log("Another dry run can't continue after this: %s", reason)
		return nil
	}
	file, err := os.Create(d.Options.Programs.Unfinished)
	if err != nil {
		return err
	}
	defer file.Close()
	// This is a seventh of the size for GCC, and takes seconds.
	compressed, err := gzip.NewWriterLevel(file, gzip.BestSpeed)
	if err != nil {
		return err
	}
	buffered := bufio.NewWriterSize(compressed, 1<<20)
	w := &archiveWriter{tar.NewWriter(buffered)}
	if err := errors.Join(d.addProgress(w), w.Close(), buffered.Flush(), compressed.Close(), file.Close()); err != nil {
		return err
	}
	d.Log("Wrote what there is so far")
	return nil
}

func (d *dryRun) addProgress(w *archiveWriter) error {
	status := unfinished{Command: d.progress.failed, Deleted: []string{}}
	for name := range d.progress.before {
		if _, err := os.Lstat(d.root + "/" + name); errors.Is(err, fs.ErrNotExist) {
			status.Deleted = append(status.Deleted, name)
		} else if err != nil {
			return err
		}
	}
	data, err := json.Marshal(status)
	if err != nil {
		return err
	}
	if err := errors.Join(w.WriteHeader(&tar.Header{Name: statusFile, Size: int64(len(data)), Mode: 0o644}), second(w.Write(data))); err != nil {
		return err
	}
	directories, err := d.progressDirectories()
	if err != nil {
		return err
	}
	// What the clock of the file system returned could be the time of a change as well.
	started := d.progress.others.Started()
	return errors.Join(
		w.addTree("build", directories["build"], func(_ string, info fs.FileInfo) bool {
			status, ok := info.Sys().(*syscall.Stat_t)
			return !ok || status.Ctim.Nano() >= started
		}),
		w.addTree("install", directories["install"], nil),
		w.addTree("state", directories["state"], func(name string, _ fs.FileInfo) bool { return !isTemporary(name) }),
		w.addTree("generated", directories["generated"], nil),
		w.addTree(earlierDirectory, d.Temporary(), func(name string, _ fs.FileInfo) bool { return isTrace(name) }),
		w.addTree(earlierDirectory, d.recording(), func(name string, _ fs.FileInfo) bool { return isTrace(name) }),
	)
}

func second(_ int, err error) error { return err }

// progressDirectories returns where the directories of an archive are from.
func (d *dryRun) progressDirectories() (map[string]string, error) {
	install, err := d.InstallRoot()
	return map[string]string{
		"build":          d.root,
		"install":        install,
		"state":          d.Directory + "/state",
		"generated":      d.Temporary() + "/generated",
		earlierDirectory: d.Directory + "/" + earlierDirectory,
	}, err
}

// isTrace matches what build-tracer writes about a command.
func isTrace(name string) bool {
	return !strings.Contains(name, "/") && (strings.HasSuffix(name, ".trace") || strings.HasSuffix(name, ".processes"))
}

// isTemporary returns whether the stand-in can do without part of its state. What it actually
// compiled takes most of the space, and it creates that again if something needs it.
func isTemporary(name string) bool {
	first, _, _ := strings.Cut(name, "/")
	switch first {
	case "actual", "archives", "failed_links", "log", "needed_programs", "needed_sources":
		return true
	}
	return strings.HasPrefix(first, "inspected-") || strings.HasPrefix(first, "template-")
}

type archiveWriter struct {
	*tar.Writer
}

// addTree adds the files of a directory that a function returns true for.
func (w *archiveWriter) addTree(prefix, root string, includes func(name string, info fs.FileInfo) bool) error {
	if !artifact.IsDirectory(root) {
		return nil
	}
	return artifact.Walk(root, func(name string, entry fs.DirEntry) error {
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if includes != nil && !includes(name, info) {
			return nil
		}
		return w.add(prefix+"/"+name, root+"/"+name, info)
	})
}

func (w *archiveWriter) add(name, full string, info fs.FileInfo) error {
	target := ""
	switch {
	case info.Mode()&fs.ModeSymlink != 0:
		var err error
		if target, err = os.Readlink(full); err != nil {
			return err
		}
	case !info.IsDir() && !info.Mode().IsRegular():
		// Nothing listens to sockets and the like anymore.
		return nil
	}
	header, err := tar.FileInfoHeader(info, target)
	if err != nil {
		return err
	}
	// Make compares times, so these have to be exact.
	header.Name, header.Format = name, tar.FormatPAX
	header.AccessTime, header.ChangeTime = time.Time{}, time.Time{}
	if err := w.WriteHeader(header); err != nil || !info.Mode().IsRegular() {
		return err
	}
	file, err := os.Open(full)
	if err != nil {
		return err
	}
	defer file.Close()
	_, err = io.Copy(w, file)
	return err
}

// openArchive returns what reads an archive, and what to close after that.
func openArchive(name string) (*tar.Reader, io.Closer, error) {
	file, err := os.Open(name)
	if err != nil {
		return nil, nil, err
	}
	compressed, err := gzip.NewReader(bufio.NewReaderSize(file, 1<<20))
	if err != nil {
		return nil, nil, errors.Join(err, file.Close())
	}
	return tar.NewReader(compressed), file, nil
}

// continues returns whether this continues after another dry run.
func (d *dryRun) continues() bool {
	return d.Options.Programs != nil && d.Options.Programs.Continues != ""
}

// skipFinished leaves out the commands that the other dry run finished.
func (d *dryRun) skipFinished() error {
	if !d.continues() {
		return nil
	}
	r, file, err := openArchive(d.Options.Programs.Continues)
	if err != nil {
		return err
	}
	defer file.Close()
	if _, err := r.Next(); err != nil {
		return err
	}
	if err := json.NewDecoder(r).Decode(&d.unfinished); err != nil {
		return err
	}
	d.commands = d.commands[d.unfinished.Command:]
	return nil
}

// restoreProgress adds what the other dry run wrote. To all else, that is part of the first
// command.
func (d *dryRun) restoreProgress() error {
	if !d.continues() {
		return nil
	}
	for _, name := range d.unfinished.Deleted {
		if err := os.RemoveAll(d.root + "/" + name); err != nil {
			return err
		}
	}
	directories, err := d.progressDirectories()
	if err != nil {
		return err
	}
	r, file, err := openArchive(d.Options.Programs.Continues)
	if err != nil {
		return err
	}
	defer file.Close()
	// Adding a file changes the time of its directory.
	times := map[string]time.Time{}
	for {
		header, err := r.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		prefix, name, _ := strings.Cut(path.Clean(header.Name), "/")
		if name == "" {
			continue
		}
		full := directories[prefix] + "/" + name
		if header.Typeflag == tar.TypeDir {
			times[full] = header.ModTime
		}
		if err := extract(r, header, full); err != nil {
			return err
		}
	}
	for full, modified := range times {
		if err := os.Chtimes(full, modified, modified); err != nil {
			return err
		}
	}
	d.Log("Continuing after an earlier dry run")
	// The command that failed had added this.
	return errors.Join(d.changeLibtool(libtoolLine, ""), d.moveStopped())
}

func extract(r io.Reader, header *tar.Header, full string) error {
	if header.Typeflag == tar.TypeDir {
		return errors.Join(os.MkdirAll(full, 0o755), os.Chmod(full, fs.FileMode(header.Mode)))
	}
	if err := errors.Join(os.RemoveAll(full), os.MkdirAll(path.Dir(full), 0o755)); err != nil {
		return err
	}
	if header.Typeflag == tar.TypeSymlink {
		return os.Symlink(header.Linkname, full)
	}
	file, err := os.OpenFile(full, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = io.Copy(file, r)
	return errors.Join(err, file.Close(), os.Chmod(full, fs.FileMode(header.Mode)), os.Chtimes(full, header.ModTime, header.ModTime))
}

// moveStopped keeps the list of commands that the other dry run stopped apart from any others.
func (d *dryRun) moveStopped() error {
	err := os.Rename(d.Directory+"/state/"+units.Stopped, d.Directory+"/"+units.Stopped)
	if errors.Is(err, fs.ErrNotExist) {
		return errors.New("no command of Make got stopped, so none needed a program")
	}
	return err
}

// checkContinued returns whether Make ran all commands again that the other dry run stopped. If
// not, the output just has a file with the first one.
func (d *dryRun) checkContinued() (bool, error) {
	if !d.continues() {
		return true, nil
	}
	stopped, err := bstbuild.ReadLines[units.Command](d.Directory + "/" + units.Stopped)
	if err != nil {
		return false, err
	}
	missing := map[string]bool{}
	for _, c := range stopped {
		missing[fmt.Sprintf("%q in %s", c.Arguments, c.Directory)] = true
	}
	lists, err := filepath.Glob(d.Temporary() + "/*.processes")
	if err != nil {
		return false, err
	}
	for _, list := range lists {
		processes, err := bstbuild.ReadLines[units.Command](list)
		if err != nil {
			return false, err
		}
		for _, p := range processes {
			delete(missing, fmt.Sprintf("%q in %s", p.Arguments, p.Directory))
		}
	}
	if len(missing) == 0 {
		return true, nil
	}
	first := slices.Sorted(maps.Keys(missing))[0]
	d.Log("Make didn't run this again: %s", first)
	return false, os.WriteFile(d.Output+"/"+notContinued, []byte(first), 0o644)
}
