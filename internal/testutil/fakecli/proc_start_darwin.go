//go:build darwin

package fakecli

import (
	"encoding/binary"
	"fmt"
	"syscall"
	"time"
	"unsafe"
)

// procStart returns the wall-clock instant the OS created this process. The
// kernel stamps it at fork, before the re-executed test image loads and
// before the Go runtime initializes, so reading it never carries the exec
// noise a Main timestamp does (SOH-869).
//
// The value comes from the raw sysctl KERN_PROC_PID (MIB CTL_KERN, KERN_PROC,
// KERN_PROC_PID, pid): the returned struct kinfo_proc begins with the process
// start timeval. On the macOS version measured here (26.x arm64) the pair is
// an absolute wall-clock (sec, usec) — the derived instant falls inside the
// parent's fork window to under a millisecond; the probe logs beside the
// SOH-869 report record it. An uptime-seconds spelling (sec = seconds since
// boot) is accepted too, converted through kern.boottime. Any other layout is
// an error, never a guess.
func procStart() (time.Time, time.Duration, error) {
	const (
		ctlKern     = 1
		kernBootime = 21
		kernProc    = 14
		kernProcPID = 1
	)
	mib := [4]int32{ctlKern, kernProc, kernProcPID, int32(syscall.Getpid())}
	buf := make([]byte, 1024)
	size := uintptr(len(buf))
	_, _, errno := syscall.Syscall6(syscall.SYS___SYSCTL,
		uintptr(unsafe.Pointer(&mib[0])), uintptr(len(mib)),
		uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&size)), 0, 0)
	if errno != 0 {
		return time.Time{}, 0, fmt.Errorf("fakecli: sysctl kern.proc.pid: %s", errno)
	}
	if size < 16 {
		return time.Time{}, 0, fmt.Errorf("fakecli: kern.proc.pid returned %d bytes, want a start timeval", size)
	}
	sec := int64(binary.LittleEndian.Uint64(buf[0:8]))
	usec := int64(binary.LittleEndian.Uint64(buf[8:16]))
	if usec < 0 || usec >= 1_000_000 {
		return time.Time{}, 0, fmt.Errorf("fakecli: kern.proc.pid start usec %d outside [0, 1s)", usec)
	}
	now := time.Now()
	// The absolute wall-clock spelling (measured on macOS 26.x).
	wall := time.Unix(sec, usec*1000)
	if procStartPlausible(wall, now) {
		return wall, ProcStartResolution, nil
	}
	// The uptime-seconds spelling: convert through the boot instant.
	bootMib := [2]int32{ctlKern, kernBootime}
	bootBuf := make([]byte, 16)
	bootSize := uintptr(len(bootBuf))
	_, _, errno = syscall.Syscall6(syscall.SYS___SYSCTL,
		uintptr(unsafe.Pointer(&bootMib[0])), uintptr(len(bootMib)),
		uintptr(unsafe.Pointer(&bootBuf[0])), uintptr(unsafe.Pointer(&bootSize)), 0, 0)
	if errno != 0 {
		return time.Time{}, 0, fmt.Errorf("fakecli: sysctl kern.boottime: %s", errno)
	}
	boot := time.Unix(int64(binary.LittleEndian.Uint64(bootBuf[0:8])), int64(binary.LittleEndian.Uint64(bootBuf[8:16]))*1000)
	if sec < 0 || sec > int64(now.Sub(boot).Seconds())+60 {
		return time.Time{}, 0, fmt.Errorf("fakecli: kern.proc.pid start sec %d is neither an absolute time nor a boot-relative one", sec)
	}
	up := boot.Add(time.Duration(sec)*time.Second + time.Duration(usec)*time.Microsecond)
	if !procStartPlausible(up, now) {
		return time.Time{}, 0, fmt.Errorf("fakecli: kern.proc.pid start %s is neither absolute nor boot-relative to the boot %s", up, boot)
	}
	return up, ProcStartResolution, nil
}

// ProcStartResolution is the minimum margin of the creation instant procStart
// reports: the kern.proc.pid start pair is in microseconds (SOH-881).
const ProcStartResolution = time.Microsecond
