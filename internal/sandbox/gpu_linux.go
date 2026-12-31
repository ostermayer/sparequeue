package sandbox

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
)

// Render nodes cover Mesa and ROCm. Discover all GPU indices, including
// machines with more than four NVIDIA cards.
func gpuDevices() []string {
	var devices []string
	for _, pattern := range []string{"/dev/dri/renderD[0-9]*", "/dev/kfd", "/dev/nvidia[0-9]*",
		"/dev/nvidiactl", "/dev/nvidia-uvm", "/dev/nvidia-uvm-tools", "/dev/nvidia-modeset", "/dev/nvidia-caps/nvidia-cap*"} {
		names, _ := filepath.Glob(pattern)
		for _, name := range names {
			if info, err := os.Lstat(name); err == nil && info.Mode()&os.ModeCharDevice != 0 {
				devices = append(devices, name)
			}
		}
	}
	return devices
}

func (r *runtimeFiles) drivers() {
	if len(gpuDevices()) == 0 {
		return
	}
	for _, dir := range []string{"/run/opengl-driver/lib", "/opt/rocm/lib", "/opt/rocm/lib64", "/opt/cuda/lib64", "/usr/local/cuda/lib64"} {
		if info, err := os.Stat(dir); err == nil && info.IsDir() {
			r.env = append(r.env, dir)
		}
	}
	// ICD files may name the driver by soname or by absolute path.
	for _, folder := range []string{"/usr/share", "/etc", "/usr/local/share", "/run/opengl-driver/share"} {
		manifests, _ := filepath.Glob(folder + "/vulkan/icd.d/*.json")
		for _, path := range manifests {
			r.manifest(path, true)
		}
	}
	for _, name := range []string{"libvulkan.so.1", "libcuda.so.1", "libnvidia-ml.so.1",
		"libnvidia-ptxjitcompiler.so.1", "libnvidia-nvvm.so.4", "libamdhip64.so", "libhsa-runtime64.so.1", "libOpenCL.so.1"} {
		r.library(name, nil)
	}
	// OpenCL manifests use plain text.
	manifests, _ := filepath.Glob("/etc/OpenCL/vendors/*.icd")
	for _, path := range manifests {
		r.manifest(path, false)
	}
}

func (r *runtimeFiles) manifest(path string, vulkan bool) {
	data := readRegular(path)
	if len(data) == 0 {
		return
	}
	name := strings.TrimSpace(string(data))
	if vulkan {
		var m struct {
			ICD struct {
				Library string `json:"library_path"`
			}
		}
		if json.Unmarshal(data, &m) != nil || m.ICD.Library == "" {
			return
		}
		name = m.ICD.Library
	}
	r.paths[path] = true
	if !filepath.IsAbs(name) && strings.Contains(name, "/") {
		name = filepath.Join(filepath.Dir(path), name)
	}
	r.library(name, nil)
}

func gpuFlags() []string {
	var flags []string
	devices := gpuDevices()
	if len(devices) > 0 {
		flags = append(flags, "--setenv", "XDG_DATA_DIRS", "/usr/share:/usr/local/share:/run/opengl-driver/share")
		for _, path := range []string{"/sys/class/drm", "/sys/class/kfd", "/sys/dev/char", "/sys/bus/pci", "/sys/devices/virtual/kfd",
			"/sys/devices/system/cpu", "/sys/devices/system/node", "/sys/module/nvidia_uvm", "/sys/module/nvidia_modeset", "/sys/module/nvidia_drm", "/sys/module/i915", "/sys/module/xe", "/usr/share/libdrm/amdgpu.ids", "/sys/module/amdgpu", "/sys/module/nvidia", "/usr/share/drirc.d", "/opt/rocm/amdgcn/bitcode", "/usr/share/rocm/amdgcn/bitcode"} {
			flags = append(flags, "--ro-bind-try", path, path)
		}
	}
	// sysfs class entries are links. Mount only their GPU targets.
	if len(devices) > 0 {
		for _, pattern := range []string{"/sys/class/drm/renderD*/device", "/sys/bus/pci/devices/*"} {
			matches, _ := filepath.Glob(pattern)
			for _, device := range matches {
				class, _ := os.ReadFile(device + "/class")
				if strings.Contains(pattern, "pci") && !strings.HasPrefix(string(class), "0x03") {
					continue
				}
				if real, err := filepath.EvalSymlinks(device); err == nil && strings.HasPrefix(real, "/sys/devices/") {
					flags = append(flags, "--ro-bind", real, real)
				}
			}
		}
	}
	for _, device := range devices {
		flags = append(flags, "--dev-bind", device, device)
	}
	return flags
}
