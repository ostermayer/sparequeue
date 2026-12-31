package config

import (
	"errors"
	"slices"
)

// ExportLimits configures bounds on Git repository exports for a hub. Zero uses defaults.
type ExportLimits struct {
	MaxListingMiB int `json:"max_listing_mib,omitempty"`
	MaxFiles      int `json:"max_files,omitempty"`
	MaxFileMiB    int `json:"max_file_mib,omitempty"`
	MaxTotalMiB   int `json:"max_total_mib,omitempty"`
}

func (e ExportLimits) check() error {
	return errors.Join(
		checkBound("export.max_listing_mib", e.MaxListingMiB, 1024),
		checkBound("export.max_files", e.MaxFiles, 1_000_000),
		checkBound("export.max_file_mib", e.MaxFileMiB, 4096),
		checkBound("export.max_total_mib", e.MaxTotalMiB, 65536),
	)
}

func checkBound(name string, value, most int) error {
	if value < 0 || value > most {
		return errors.New(name + " is out of range")
	}
	return nil
}

// AllowsModel reports whether this configured worker is allowed to advertise and claim model.
func (m Machine) AllowsModel(model string) bool {
	if len(m.Models) == 0 {
		return true
	}
	return slices.Contains(m.Models, model)
}
