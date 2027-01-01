package files

import (
	"errors"
	"io/fs"
	"os"
	"sync"

	"github.com/sstriker/buildstream-bazel/internal/bstbuild/artifact"
)

// workers is how many files to process at a time. It doesn't depend on the number of cores,
// as most of the time goes to waiting for the file system, which may be a remote one.
const workers = 32

// Parallel has functions run at the same time.
type Parallel struct {
	queue chan func() error
	group sync.WaitGroup
	mutex sync.Mutex
	err   error
}

// NewParallel starts goroutines, which Wait ends.
func NewParallel() *Parallel {
	p := &Parallel{queue: make(chan func() error, workers)}
	for range workers {
		p.group.Go(func() {
			for run := range p.queue {
				if p.failure() == nil {
					p.add(run())
				}
			}
		})
	}
	return p
}

func (p *Parallel) add(err error) {
	if err != nil {
		p.mutex.Lock()
		defer p.mutex.Unlock()
		p.err = errors.Join(p.err, err)
	}
}

func (p *Parallel) failure() error {
	p.mutex.Lock()
	defer p.mutex.Unlock()
	return p.err
}

// Run adds a function. It returns an error if an earlier one failed.
func (p *Parallel) Run(run func() error) error {
	p.queue <- run
	return p.failure()
}

// Wait returns once all functions did. Its argument is the error of who added them.
func (p *Parallel) Wait(err error) error {
	close(p.queue)
	p.group.Wait()
	if failure := p.failure(); failure != nil {
		return failure
	}
	return err
}

// CopyTree copies a directory, which may already exist.
func CopyTree(from, to string) error {
	if err := os.MkdirAll(to, 0o755); err != nil {
		return err
	}
	p := NewParallel()
	return p.Wait(artifact.Walk(from, func(name string, entry fs.DirEntry) error {
		if entry.IsDir() {
			return os.MkdirAll(to+"/"+name, 0o755)
		}
		return p.Run(func() error {
			if entry.Type()&fs.ModeSymlink == 0 {
				return Copy(from+"/"+name, to+"/"+name)
			}
			target, err := os.Readlink(from + "/" + name)
			if err != nil {
				return err
			}
			return os.Symlink(target, to+"/"+name)
		})
	}))
}

// SetTimes gives everything in a directory the modification time of sources.
func SetTimes(root string) error {
	p := NewParallel()
	return p.Wait(artifact.Walk(root, func(name string, entry fs.DirEntry) error {
		if entry.Type()&fs.ModeSymlink != 0 {
			return nil
		}
		return p.Run(func() error { return os.Chtimes(root+"/"+name, SourceTime, SourceTime) })
	}))
}
