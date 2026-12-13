//go:build cgo

package app

/*
#include <mach/mach.h>

// A task name port grants less access than a task control port.
static int64_t swapin_ledger(int pid) {
#if defined(TASK_VM_INFO_REV6_COUNT)
    mach_port_t task = MACH_PORT_NULL;
    if (task_name_for_pid(mach_task_self(), pid, &task) != KERN_SUCCESS)
        return -1;
    task_vm_info_data_t info = {0};
    mach_msg_type_number_t count = TASK_VM_INFO_COUNT;
    kern_return_t kr = task_info(task, TASK_VM_INFO, (task_info_t)&info, &count);
    mach_port_deallocate(mach_task_self(), task);
    if (kr == KERN_SUCCESS && count >= TASK_VM_INFO_REV6_COUNT)
        return info.ledger_swapins;
#endif
    return -1;
}
*/
import "C"

const hasSwapLedger = true

func swapInBytes(pid int) *int64 {
	n := int64(C.swapin_ledger(C.int(pid)))
	if n < 0 {
		return nil
	}
	return &n
}
