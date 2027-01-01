// Package parallel processes many files at the same time.
package parallel

import (
	"errors"
	"sync"
)

// workers is how many files to process at a time. It doesn't depend on the number of cores,
// as most of the time goes to waiting for the file system, which may be a remote one.
const workers = 32

// Group has functions run at the same time.
type Group struct {
	queue chan func() error
	group sync.WaitGroup
	mutex sync.Mutex
	err   error
}

// New starts goroutines, which Wait ends.
func New() *Group {
	p := &Group{queue: make(chan func() error, workers)}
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

func (p *Group) add(err error) {
	if err != nil {
		p.mutex.Lock()
		defer p.mutex.Unlock()
		p.err = errors.Join(p.err, err)
	}
}

func (p *Group) failure() error {
	p.mutex.Lock()
	defer p.mutex.Unlock()
	return p.err
}

// Run adds a function. It returns an error if an earlier one failed.
func (p *Group) Run(run func() error) error {
	p.queue <- run
	return p.failure()
}

// Wait returns once all functions did. Its argument is the error of who added them.
func (p *Group) Wait(err error) error {
	close(p.queue)
	p.group.Wait()
	if failure := p.failure(); failure != nil {
		return failure
	}
	return err
}
