// Package program has what the main functions of programs have in common that
// repository rules run.
package program

import (
	"errors"
	"fmt"
	"io"
	"os"
	"syscall"
)

// maximumOutput is how much of the output to provide. Bonanza fails if it
// exceeds a megabyte.
const maximumOutput = 512 << 10

// maximumErrors is how much to provide of errors that are before that.
const maximumErrors = 32 << 10

// Main runs a function that writes to a log, of which it provides the last part. It also
// provides lines before that which tell about errors.
func Main(run func(log *os.File) error) {
	syscall.Umask(0o022)
	err := func() error {
		if err := FindTemporary(); err != nil {
			return err
		}
		log, err := os.CreateTemp("", "log-")
		if err != nil {
			return err
		}
		defer log.Close()
		if err := os.Remove(log.Name()); err != nil {
			return err
		}
		err = run(log)
		return errors.Join(writeEnd(os.Stderr, log), err)
	}()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

// writeEnd copies the last part of a file.
func writeEnd(output io.Writer, file *os.File) error {
	size, err := file.Seek(0, io.SeekEnd)
	if err != nil {
		return err
	}
	omitted := max(0, size-maximumOutput)
	if omitted > 0 {
		if _, err := file.Seek(0, io.SeekStart); err != nil {
			return err
		}
		if _, err := output.Write(Errors(io.LimitReader(file, omitted), maximumErrors)); err != nil {
			return err
		}
		fmt.Fprintf(output, "Omitted the first %d bytes of the output\n", omitted)
	}
	if _, err := file.Seek(omitted, io.SeekStart); err != nil {
		return err
	}
	_, err = io.Copy(output, file)
	return err
}

// FindTemporary has temporary files be in the current directory if there is no
// other place for these.
func FindTemporary() error {
	if file, err := os.CreateTemp("", "test-"); err == nil {
		return errors.Join(file.Close(), os.Remove(file.Name()))
	}
	here, err := os.Getwd()
	if err != nil {
		return err
	}
	return os.Setenv("TMPDIR", here)
}
