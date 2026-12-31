// Command install-cmake-project builds a CMake project and installs it.
//
//	install-cmake-project <source> <prefix> <destination> [<variable>=<value>...]
//
// The project gets configured for the destination, but the files end up in the prefix.
package main

import (
	"fmt"
	"os"
	"os/exec"

	"github.com/sstriker/buildstream-bazel/internal/bstbuild/files"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/program"
)

func install(log *os.File, source, prefix, destination string, defines []string) error {
	temporary, err := os.MkdirTemp("", "install-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(temporary)
	build, staging := temporary+"/build", temporary+"/staging"
	configure := []string{
		"-S", source, "-B", build, "-G", "Ninja", "-DCMAKE_BUILD_TYPE=Release",
		"-DBUILD_SHARED_LIBS=OFF", "-DCMAKE_INSTALL_LIBDIR=lib", "-DCMAKE_INSTALL_PREFIX=" + destination,
	}
	for _, define := range defines {
		configure = append(configure, "-D"+define)
	}
	for _, arguments := range [][]string{configure, {"--build", build}, {"--install", build}} {
		command := exec.Command("cmake", arguments...)
		command.Env = append(os.Environ(), "DESTDIR="+staging)
		command.Stdout, command.Stderr = log, log
		if err := command.Run(); err != nil {
			return fmt.Errorf("cmake %s: %w", arguments[0], err)
		}
	}
	// These can be different file systems.
	return files.CopyTree(staging+destination, prefix)
}

func main() {
	program.Main(func(log *os.File) error {
		if len(os.Args) < 4 {
			return fmt.Errorf("usage: %s <source> <prefix> <destination> [<variable>=<value>...]", os.Args[0])
		}
		return install(log, os.Args[1], os.Args[2], os.Args[3], os.Args[4:])
	})
}
