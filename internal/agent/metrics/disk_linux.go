package metrics

import (
	"fmt"
	"syscall"
)

// diskUsage reports the filesystem holding path as df does.
func diskUsage(path string) (used, total uint64, err error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return 0, 0, fmt.Errorf("statfs %s: %w", path, err)
	}
	// Block counts are in fragments, which older kernels do not report.
	unit := uint64(st.Frsize)
	if unit == 0 {
		unit = uint64(st.Bsize)
	}
	return (st.Blocks - st.Bfree) * unit, st.Blocks * unit, nil
}
