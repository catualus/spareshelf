//go:build windows

package procgroup

import (
	"fmt"
	"log"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// The ssh that comes with Windows can stop for good when a server hangs up. It closes its
// input then, and if it has begun to read from that at the very same moment, it first waits
// for the reading to end: for something to come in that nobody is going to send. It has not
// said anything by then, and looks at neither the clock nor the connection any more, so its
// ServerAliveInterval does not help. Of those whose server went just as it should have
// answered, one in twelve did that. Whatever had started it waited with it, a check of the
// storage until it was given up on after four hours.
//
// From outside it is an ssh with nothing to do, like any that nobody has asked for anything.
// But Windows can say what a program's threads wait for, and in an ssh that is well none of
// them waits for another. Windows can also call the reading off. Then the ssh ends by itself
// and says why, as it should have, and whatever started it needs to know nothing of all this.

// still is at how many looks in a row an ssh has to have done nothing since the one before,
// for Windows to be asked about it. That takes a fifth of a second, which is a lot in the
// middle of a game. One that is well does not get there with the options Spareshelf gives it:
// it asks its server every half a minute whether that is still there.
const still = 4

// watch looks after every ssh that this program starts, or that something it has started does.
func watch() {
	var seen map[uint32]rest
	for {
		time.Sleep(LookEvery)
		seen = look(seen)
	}
}

// rest is how much an ssh has done in its life, and at how many looks in a row that was no
// more than at the one before.
type rest struct {
	done  uint64
	looks int
}

// look gets every ssh going again that has stopped. before is what the last look found, and
// what this one does is for the next.
func look(before map[uint32]rest) map[uint32]rest {
	now := map[uint32]rest{}
	for _, pid := range inJob() {
		done, ok := workOfSSH(pid)
		if !ok {
			continue
		}
		r := rest{done: done}
		if was, ok := before[pid]; ok && was.done == done {
			r.looks = was.looks + 1
		}
		if r.looks == still { // and not after that: to stop later it would have to do something
			switch stopped, err := goOn(pid); {
			case err != nil:
				log.Printf("ssh: whether one has stopped for good: %v", err)
				r.looks = 0
			case stopped:
				log.Print("ssh: one had stopped for good when its server hung up, and was told to go on")
			}
		}
		now[pid] = r
	}
	return now
}

// inJob is every process in the job: this one, what it has started and what that has.
func inJob() []uint32 {
	var list struct { // JOBOBJECT_BASIC_PROCESS_ID_LIST
		assigned, listed uint32
		ids              [1024]uintptr
	}
	// Not by way of the function in windows: that one leaves list where Go may move it.
	ok, _, err := processesInJob.Call(uintptr(job), windows.JobObjectBasicProcessIdList,
		uintptr(unsafe.Pointer(&list)), unsafe.Sizeof(list), 0)
	if ok == 0 && err != windows.ERROR_MORE_DATA { // as many as there was room for, then
		return nil
	}
	var pids []uint32
	for _, id := range list.ids[:min(int(list.listed), len(list.ids))] {
		pids = append(pids, uint32(id))
	}
	return pids
}

var (
	kernel32          = windows.NewLazySystemDLL("kernel32.dll")
	processesInJob    = kernel32.NewProc("QueryInformationJobObject")
	cancelReading     = kernel32.NewProc("CancelSynchronousIo")
	processOfThread   = kernel32.NewProc("GetProcessIdOfThread")
	processCycles     = kernel32.NewProc("QueryProcessCycleTime")
	advapi32          = windows.NewLazySystemDLL("advapi32.dll")
	openWaitChains    = advapi32.NewProc("OpenThreadWaitChainSession")
	closeWaitChains   = advapi32.NewProc("CloseThreadWaitChainSession")
	waitChainOfThread = advapi32.NewProc("GetThreadWaitChain")
)

// workOfSSH is how many turns of the processor pid has had, if it is an ssh.
func workOfSSH(pid uint32) (turns uint64, ok bool) {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return 0, false
	}
	defer windows.CloseHandle(h)
	name := make([]uint16, 1024)
	n := uint32(len(name))
	if windows.QueryFullProcessImageName(h, 0, &name[0], &n) != nil ||
		!strings.EqualFold(filepath.Base(windows.UTF16ToString(name[:n])), "ssh.exe") {
		return 0, false
	}
	got, _, _ := processCycles.Call(uintptr(h), uintptr(unsafe.Pointer(&turns)))
	return turns, got != 0
}

// asking is held while Windows is asked what threads wait for. Asked from two sides at once,
// it brought the whole program down.
var asking sync.Mutex

// goOn has pid go on, if one of its threads waits for another one that is reading or writing.
func goOn(pid uint32) (stopped bool, err error) {
	asking.Lock()
	defer asking.Unlock()
	session, _, err := openWaitChains.Call(0, 0)
	if session == 0 {
		return false, fmt.Errorf("ask what it waits for: %w", err)
	}
	defer func() { _, _, _ = closeWaitChains.Call(session) }()

	all, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPTHREAD, 0)
	if err != nil {
		return false, fmt.Errorf("list its threads: %w", err)
	}
	defer windows.CloseHandle(all)
	t := windows.ThreadEntry32{Size: uint32(unsafe.Sizeof(windows.ThreadEntry32{}))}
	for err = windows.Thread32First(all, &t); err == nil; err = windows.Thread32Next(all, &t) {
		if t.OwnerProcessID != pid {
			continue
		}
		if other, waits := waitsFor(session, t.ThreadID); waits && callOff(pid, other) {
			stopped = true
		}
	}
	if err != windows.ERROR_NO_MORE_FILES {
		return stopped, fmt.Errorf("list its threads: %w", err)
	}
	return stopped, nil
}

// link is a WAITCHAIN_NODE_INFO, with what is of use here. thread is that of a thread; of
// anything else that can be waited for, its name is there.
type link struct {
	kind, _   uint32 // and its status
	_, thread uint32 // after its process
	_         [33]uint64
}

// waitsFor is the thread whose end thread waits for, if that is what it is doing.
func waitsFor(session uintptr, thread uint32) (other uint32, waits bool) {
	const aThreadsEnd, aThread = 6, 8 // WctThreadWaitType, WctThreadType
	var chain [16]link
	n, circle := uint32(len(chain)), int32(0)
	// It fails for one that has just ended.
	if ok, _, _ := waitChainOfThread.Call(session, 0, 0, uintptr(thread), uintptr(unsafe.Pointer(&n)),
		uintptr(unsafe.Pointer(&chain)), uintptr(unsafe.Pointer(&circle))); ok == 0 {
		return 0, false
	}
	if n < 3 || chain[1].kind != aThreadsEnd || chain[2].kind != aThread {
		return 0, false
	}
	return chain[2].thread, true
}

// callOff ends what a thread of pid is reading or writing, and reports whether it was.
func callOff(pid, thread uint32) bool {
	h, err := windows.OpenThread(windows.THREAD_TERMINATE|windows.THREAD_QUERY_LIMITED_INFORMATION, false, thread)
	if err != nil {
		return false
	}
	defer windows.CloseHandle(h)
	// The thread may have ended since, and its number be another program's.
	if owner, _, _ := processOfThread.Call(uintptr(h)); uint32(owner) != pid {
		return false
	}
	ok, _, _ := cancelReading.Call(uintptr(h))
	return ok != 0
}
