package hardware

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDetectPlatform(t *testing.T) {
	write := func(path, content string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	// QEMU/KVM VM fixture
	vmSys := filepath.Join(t.TempDir(), "sys")
	vmProc := filepath.Join(t.TempDir(), "proc")
	write(filepath.Join(vmSys, "class/dmi/id/sys_vendor"), "QEMU\n")
	write(filepath.Join(vmSys, "class/dmi/id/product_name"), "Standard PC (Q35 + ICH9, 2009)\n")
	write(filepath.Join(vmProc, "cpuinfo"), "model name\t: Example vCPU\nflags\t: fpu vmx hypervisor\n")
	vm := DetectPlatform(vmSys, vmProc)
	if !vm.Virtualized || vm.Hypervisor != "QEMU/KVM" || vm.CPUModel != "Example vCPU" || vm.PlatformModel != "QEMU Standard PC (Q35 + ICH9, 2009)" {
		t.Fatalf("unexpected VM platform: %+v", vm)
	}

	// Bare-metal fixture
	bmSys := filepath.Join(t.TempDir(), "sys")
	bmProc := filepath.Join(t.TempDir(), "proc")
	write(filepath.Join(bmSys, "class/dmi/id/sys_vendor"), "ExampleVendor\n")
	write(filepath.Join(bmSys, "class/dmi/id/product_name"), "Mini Router\n")
	write(filepath.Join(bmProc, "cpuinfo"), "model name\t: Example CPU\nflags\t: fpu vmx\n")
	bm := DetectPlatform(bmSys, bmProc)
	if bm.Virtualized || bm.Hypervisor != "" {
		t.Fatalf("bare-metal must not be marked virtualized: %+v", bm)
	}
}
