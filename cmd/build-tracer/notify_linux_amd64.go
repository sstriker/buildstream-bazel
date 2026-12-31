//go:build linux && amd64

package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"unsafe"
)

// Compilers look for each header in all directories they get passed, of which
// there can be hundreds. Nearly all attempts to open a file fail in that case.
// Having each of those stop twice, for a single thread to deal with, makes
// builds many times slower. So have the kernel send notifications of them,
// which any number of threads can handle, and which only suspend a process once.
//
// Notifications are sent prior to performing the system call. Whether it is
// going to succeed is determined by looking up the file.

const (
	sysSeccomp = 317
	sysOpenat2 = 437

	seccompSetModeFilter                = 1
	seccompFilterFlagNewListener        = 1 << 3
	seccompFilterFlagWaitKillable       = 1 << 5
	seccompUserNotifFlagContinue        = 1
	seccompUserNotifFdSyncWakeUp        = 1
	seccompIoctlNotifRecv               = 0xc0502100
	seccompIoctlNotifSend               = 0xc0182101
	seccompIoctlNotifIDValid            = 0x40082102
	seccompIoctlNotifSetFlags           = 0x40082104
	resolveInRoot                       = 0x10
	oPath                               = 0x200000
	pollIn, pollErr, pollHup      int16 = 0x1, 0x8, 0x10
)

// notification is struct seccomp_notif.
type notification struct {
	id                 uint64
	pid                uint32
	flags              uint32
	nr                 int32
	arch               uint32
	instructionPointer uint64
	args               [6]uint64
}

// response is struct seccomp_notif_resp.
type response struct {
	id    uint64
	value int64
	errno int32
	flags uint32
}

// ioctl calls ioctl(2) until it is no longer interrupted by a signal, which
// this process gets many of, such as when children exit. Not responding to a
// notification for that reason would suspend the process forever.
func ioctl(fd int, request uintptr, argument unsafe.Pointer) syscall.Errno {
	for {
		_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), request, uintptr(argument))
		if errno != syscall.EINTR {
			return errno
		}
	}
}

// sendListener passes the file descriptor that notifications can be received
// from to the process that traces this one.
func sendListener(socket, listener int) error {
	defer syscall.Close(socket)
	return syscall.Sendmsg(socket, []byte{0}, syscall.UnixRights(listener), nil, 0)
}

// receiveListener returns the file descriptor of sendListener(), or -1 if the
// kernel doesn't support notifications.
func receiveListener(socket int) int {
	defer syscall.Close(socket)
	data, control := make([]byte, 1), make([]byte, syscall.CmsgSpace(4))
	for {
		_, n, _, _, err := syscall.Recvmsg(socket, data, control, syscall.MSG_CMSG_CLOEXEC)
		if errors.Is(err, syscall.EINTR) {
			continue
		}
		if err != nil {
			return -1
		}
		messages, err := syscall.ParseSocketControlMessage(control[:n])
		if err != nil || len(messages) != 1 {
			return -1
		}
		fds, err := syscall.ParseUnixRights(&messages[0])
		if err != nil || len(fds) != 1 {
			return -1
		}
		return fds[0]
	}
}

// recordNotifications records reads until there are no processes left. A
// process only continues once its read got recorded, so none are missing when
// all of them are gone.
func recordNotifications(socket int, w io.Writer, reads *readRecorder, processes *processRecorder) {
	listener := receiveListener(socket)
	if listener < 0 {
		return
	}
	handleNotifications(listener, func(n *notification) {
		if n.nr == syscall.SYS_OPENAT && n.args[2]&syscall.O_ACCMODE == syscall.O_RDONLY {
			handleOpen(listener, n, w, reads)
		}
		if processes != nil && ioctl(listener, seccompIoctlNotifIDValid, unsafe.Pointer(&n.id)) == 0 {
			processes.call(int(n.pid), n.nr, n.args)
		}
	})
}

// handleNotifications has a function look at each system call before the process
// continues. It returns once all processes are gone, including ones that outlive
// the command.
func handleNotifications(listener int, handle func(n *notification)) {
	// Continue processes on the processor that handled the notification.
	// Older kernels don't support this.
	_, _, _ = syscall.Syscall(syscall.SYS_IOCTL, uintptr(listener), seccompIoctlNotifSetFlags, seccompUserNotifFdSyncWakeUp)
	// The kernel wakes up all threads that wait for a notification, which is
	// a waste of time if there are many.
	var threads sync.WaitGroup
	defer threads.Wait()
	for range max(runtime.NumCPU()/4, 2) {
		threads.Go(func() {
			for {
				var n notification
				switch errno := ioctl(listener, seccompIoctlNotifRecv, unsafe.Pointer(&n)); errno {
				case 0:
				case syscall.ENOENT:
					// Either the process got killed, or
					// there are none left.
					if hungUp(listener) {
						return
					}
					continue
				default:
					fmt.Fprintf(os.Stderr, "build-tracer: receive notification: %v\n", errno)
					os.Exit(1)
				}
				handle(&n)
				// This fails if the process got killed.
				ioctl(listener, seccompIoctlNotifSend, unsafe.Pointer(&response{id: n.id, flags: seccompUserNotifFlagContinue}))
			}
		})
	}
}

func hungUp(fd int) bool {
	request := struct {
		fd              int32
		events, revents int16
	}{fd: int32(fd), events: pollIn}
	n, _, errno := syscall.Syscall(syscall.SYS_POLL, uintptr(unsafe.Pointer(&request)), 1, 0)
	return errno == 0 && n == 1 && request.revents&(pollErr|pollHup) != 0
}

// handleOpen records the file that a process is about to open, if there is one.
func handleOpen(listener int, n *notification, w io.Writer, reads *readRecorder) {
	pid, flags := int(n.pid), n.args[2]
	path := resolveOpenPath(pid, int32(n.args[0]), readCString(pid, uintptr(n.args[1]), 4096))
	reads.create.open(path)
	if path == "" || !reads.wants(path, flags) || !canOpen(pid, path, flags) {
		return
	}
	// The process ID may be that of another process by now.
	if ioctl(listener, seccompIoctlNotifIDValid, unsafe.Pointer(&n.id)) != 0 {
		return
	}
	reads.record(w, pid, path, flags, 3)
}

// canOpen returns whether a process is able to open a file for reading.
func canOpen(pid int, path string, flags uint64) bool {
	for {
		// Network and FUSE file systems get interrupted by signals.
		if err := tryOpen(pid, path, flags); err != syscall.EINTR {
			return err == nil
		}
	}
}

func tryOpen(pid int, path string, flags uint64) error {
	if !strings.HasPrefix(path, "/") || strings.HasPrefix(path, "/proc/") {
		// Can't be looked up on behalf of another process.
		return nil
	}
	// The process may have another root directory than this one.
	root, err := syscall.Open("/proc/"+strconv.Itoa(pid)+"/root", oPath|syscall.O_DIRECTORY|syscall.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer syscall.Close(root)
	name, err := syscall.BytePtrFromString(path)
	if err != nil {
		return err
	}
	how := struct{ flags, mode, resolve uint64 }{
		flags:   oPath | syscall.O_CLOEXEC | flags&(syscall.O_NOFOLLOW|syscall.O_DIRECTORY),
		resolve: resolveInRoot,
	}
	fd, _, errno := syscall.Syscall6(sysOpenat2, uintptr(root), uintptr(unsafe.Pointer(name)), uintptr(unsafe.Pointer(&how)), unsafe.Sizeof(how), 0, 0)
	if errno != 0 {
		return errno
	}
	defer syscall.Close(int(fd))
	var info syscall.Stat_t
	if err := syscall.Fstat(int(fd), &info); err != nil {
		return err
	}
	if info.Mode&syscall.S_IFMT == syscall.S_IFLNK {
		return syscall.ELOOP
	}
	const readable = 4
	return syscall.Access("/proc/self/fd/"+strconv.Itoa(int(fd)), readable)
}

// openInRoot opens a regular file for reading, with a directory as the root for symlinks.
func openInRoot(root, path string) (int, error) {
	directory, err := syscall.Open(root, oPath|syscall.O_DIRECTORY|syscall.O_CLOEXEC, 0)
	if err != nil {
		return -1, err
	}
	defer syscall.Close(directory)
	name, err := syscall.BytePtrFromString(path)
	if err != nil {
		return -1, err
	}
	how := struct{ flags, mode, resolve uint64 }{
		flags:   syscall.O_RDONLY | syscall.O_CLOEXEC | syscall.O_NONBLOCK,
		resolve: resolveInRoot,
	}
	for {
		fd, _, errno := syscall.Syscall6(sysOpenat2, uintptr(directory), uintptr(unsafe.Pointer(name)), uintptr(unsafe.Pointer(&how)), unsafe.Sizeof(how), 0, 0)
		switch errno {
		case 0:
			var info syscall.Stat_t
			if err := syscall.Fstat(int(fd), &info); err != nil || info.Mode&syscall.S_IFMT != syscall.S_IFREG {
				syscall.Close(int(fd))
				return -1, syscall.EINVAL
			}
			return int(fd), nil
		case syscall.EINTR, syscall.EAGAIN:
		default:
			return -1, errno
		}
	}
}
