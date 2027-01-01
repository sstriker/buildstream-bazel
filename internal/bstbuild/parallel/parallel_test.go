package parallel

import (
	"errors"
	"testing"
)

func TestErrors(t *testing.T) {
	first, last := errors.New("first"), errors.New("last")
	p := New()
	for range 100 {
		if p.Run(func() error { return first }) != nil {
			break
		}
	}
	if err := p.Wait(last); !errors.Is(err, first) {
		t.Errorf("got %v", err)
	}
	if err := New().Wait(last); err != last {
		t.Errorf("got %v", err)
	}
	if err := New().Wait(nil); err != nil {
		t.Errorf("got %v", err)
	}
}
