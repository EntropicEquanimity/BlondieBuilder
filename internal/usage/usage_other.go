//go:build !windows

package usage

import "runtime"

// System reports what is known without Windows: the core count. Process sampling is Windows-only for now.
func System() SystemInfo { return SystemInfo{Cores: runtime.NumCPU()} }
