//go:build windows

package launcher

import (
	"sync"
	"syscall"
	"unsafe"
)

// 让"启动器拉起的进程"跟着启动器一起结束。
//
// 光在退出时 taskkill 不够：启动器被强杀、崩溃、或者事件循环没走完退出流程时，
// uv / python 还在后台跑，用户会留下一个占着 5754 端口的孤儿进程。Windows 的
// Job Object 带 JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE：句柄一关（进程退出，哪怕崩溃），
// 系统就会把作业里的所有进程杀掉。

const (
	jobObjectExtendedLimitInformationClass = 9
	jobObjectLimitKillOnJobClose           = 0x2000
	processSetQuota                        = 0x0100
	processTerminate                       = 0x0001
)

var (
	modkernel32                 = syscall.NewLazyDLL("kernel32.dll")
	procCreateJobObjectW        = modkernel32.NewProc("CreateJobObjectW")
	procSetInformationJobObject = modkernel32.NewProc("SetInformationJobObject")
	procAssignProcessToJobObject = modkernel32.NewProc("AssignProcessToJobObject")
)

type ioCounters struct {
	ReadOperationCount  uint64
	WriteOperationCount uint64
	OtherOperationCount uint64
	ReadTransferCount   uint64
	WriteTransferCount  uint64
	OtherTransferCount  uint64
}

type jobObjectBasicLimitInformation struct {
	PerProcessUserTimeLimit int64
	PerJobUserTimeLimit     int64
	LimitFlags              uint32
	MinimumWorkingSetSize   uintptr
	MaximumWorkingSetSize   uintptr
	ActiveProcessLimit      uint32
	Affinity                uintptr
	PriorityClass           uint32
	SchedulingClass         uint32
}

type jobObjectExtendedLimitInformation struct {
	Basic          jobObjectBasicLimitInformation
	IoInfo         ioCounters
	ProcessMemoryLimit    uintptr
	JobMemoryLimit        uintptr
	PeakProcessMemoryUsed uintptr
	PeakJobMemoryUsed     uintptr
}

var (
	jobOnce   sync.Once
	jobHandle syscall.Handle
)

// processJob 创建（一次）带 kill-on-close 的作业对象。
func processJob() syscall.Handle {
	jobOnce.Do(func() {
		handle, _, _ := procCreateJobObjectW.Call(0, 0)
		if handle == 0 {
			return
		}
		info := jobObjectExtendedLimitInformation{}
		info.Basic.LimitFlags = jobObjectLimitKillOnJobClose
		procSetInformationJobObject.Call(
			handle,
			jobObjectExtendedLimitInformationClass,
			uintptr(unsafe.Pointer(&info)),
			unsafe.Sizeof(info),
		)
		jobHandle = syscall.Handle(handle)
	})
	return jobHandle
}

// assignToJob 把子进程放进作业；失败也不影响启动，只是丢了兜底。
func assignToJob(pid int) {
	job := processJob()
	if job == 0 {
		return
	}
	process, err := syscall.OpenProcess(processSetQuota|processTerminate, false, uint32(pid))
	if err != nil {
		return
	}
	defer syscall.CloseHandle(process)
	_, _, _ = procAssignProcessToJobObject.Call(uintptr(job), uintptr(process))
}
