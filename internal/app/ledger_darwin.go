//go:build cgo

package app

/*
#include <mach/mach.h>
#include <dlfcn.h>
#include <string.h>

// Private XNU ledger ABI (osfmk/kern/ledger.h). Use the original entry
// layout, not ENTRY_INFO_V2. Resolve the field by name on each kernel.
enum { ENTRY_INFO = 1, TEMPLATE_INFO = 2, MAX_FIELDS = 512 };
typedef struct { char name[32], group[32], units[32]; } ledger_field;
typedef struct { int64_t balance, credit, debit; uint64_t limit, period, last; } ledger_value;
typedef int (*ledger_fn)(int, void *, void *, void *);
static ledger_fn read_ledger;

static int swapin_index(void) {
    read_ledger = (ledger_fn)dlsym(RTLD_DEFAULT, "ledger");
    if (!read_ledger) return -1;
    int count = MAX_FIELDS;
    ledger_field fields[MAX_FIELDS] = {0};
    if (read_ledger(TEMPLATE_INFO, fields, &count, NULL) || count > MAX_FIELDS)
        return -1;
    for (int i = 0; i < count; i++) {
        if (!strncmp(fields[i].name, "swapins", sizeof(fields[i].name)) &&
            !strncmp(fields[i].units, "bytes", sizeof(fields[i].units)))
            return i;
    }
    return -1;
}

static int64_t private_swapins(int pid, int index) {
    if (index < 0 || index >= MAX_FIELDS) return -1;
    ledger_value values[MAX_FIELDS];
    int count = MAX_FIELDS;
    if (read_ledger(ENTRY_INFO, (void *)(intptr_t)pid, values, &count) ||
        count <= index || count > MAX_FIELDS)
        return -1;
    return values[index].balance;
}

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

import "sync"

var swapInIndex = sync.OnceValue(func() C.int { return C.swapin_index() })

const hasSwapLedger = true

func swapInBytes(pid int) *int64 {
	n := int64(C.private_swapins(C.int(pid), swapInIndex()))
	if n < 0 {
		n = int64(C.swapin_ledger(C.int(pid)))
	}
	if n < 0 {
		return nil
	}
	return &n
}
