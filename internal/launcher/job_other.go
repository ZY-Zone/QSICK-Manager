//go:build !windows

package launcher

// assignToJob 在非 Windows 上是空操作：那边用进程组/信号处理，先不做作业对象。
func assignToJob(pid int) {}
