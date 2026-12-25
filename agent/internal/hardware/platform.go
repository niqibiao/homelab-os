package hardware

import (
	"os"
	"path/filepath"
	"strings"
)

// PlatformInfo captures runtime-detected virtualization and CPU metadata without hardcoding private hardware.
type PlatformInfo struct {
	Virtualized   bool
	Hypervisor    string
	PlatformModel string
	CPUModel      string
}

func readFirstNonEmpty(paths ...string) string {
	for _, p := range paths {
		if v := ReadTrim(p); v != "" {
			return v
		}
	}
	return ""
}

func classifyHypervisor(sysVendor, productName, boardVendor string, hasHypervisorFlag bool) (bool, string) {
	blob := strings.ToLower(sysVendor + " " + productName + " " + boardVendor)
	switch {
	case strings.Contains(blob, "qemu") || strings.Contains(blob, "kvm") || strings.Contains(blob, "bochs") || strings.Contains(blob, "proxmox"):
		return true, "QEMU/KVM"
	case strings.Contains(blob, "vmware"):
		return true, "VMware"
	case strings.Contains(blob, "microsoft corporation") && strings.Contains(blob, "virtual"):
		return true, "Hyper-V"
	case strings.Contains(blob, "xen"):
		return true, "Xen"
	case strings.Contains(blob, "virtualbox") || strings.Contains(blob, "innotek"):
		return true, "VirtualBox"
	case strings.Contains(blob, "bhyve"):
		return true, "bhyve"
	case hasHypervisorFlag:
		return true, "Virtual Machine"
	default:
		return false, ""
	}
}

func parseCPUInfo(raw string) (model string, hasHypervisor bool) {
	for _, line := range strings.Split(raw, "\n") {
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		key := strings.TrimSpace(k)
		val := strings.TrimSpace(v)
		switch key {
		case "model name":
			if model == "" && val != "" {
				model = val
			}
		case "flags":
			for _, f := range strings.Fields(val) {
				if f == "hypervisor" {
					hasHypervisor = true
					break
				}
			}
		}
	}
	return model, hasHypervisor
}

func formatPlatformModel(vendor, product string) string {
	v := strings.TrimSpace(vendor)
	p := strings.TrimSpace(product)
	if v == "" {
		return p
	}
	if p == "" {
		return v
	}
	if strings.Contains(strings.ToLower(p), strings.ToLower(v)) {
		return p
	}
	return v + " " + p
}

// DetectPlatform inspects sysfs DMI and /proc/cpuinfo under sysRoot/procRoot.
func DetectPlatform(sysRoot, procRoot string) PlatformInfo {
	if sysRoot == "" {
		sysRoot = "/sys"
	}
	if procRoot == "" {
		procRoot = "/proc"
	}
	dmi := filepath.Join(sysRoot, "class/dmi/id")
	sysVendor := readFirstNonEmpty(filepath.Join(dmi, "sys_vendor"))
	productName := readFirstNonEmpty(filepath.Join(dmi, "product_name"))
	boardVendor := readFirstNonEmpty(filepath.Join(dmi, "board_vendor"))
	boardName := readFirstNonEmpty(filepath.Join(dmi, "board_name"))

	var cpuModel string
	var hasHypervisor bool
	if b, err := os.ReadFile(filepath.Join(procRoot, "cpuinfo")); err == nil {
		cpuModel, hasHypervisor = parseCPUInfo(string(b))
	}

	virt, hv := classifyHypervisor(sysVendor, productName, boardVendor, hasHypervisor)
	modelName := formatPlatformModel(sysVendor, productName)
	if modelName == "" {
		modelName = formatPlatformModel(boardVendor, boardName)
	}
	return PlatformInfo{
		Virtualized:   virt,
		Hypervisor:    hv,
		PlatformModel: modelName,
		CPUModel:      cpuModel,
	}
}
