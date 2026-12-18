package service

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
)

const openVPNManagedConfigMarker = "# Managed by NOVA X PANEL"

func isPanelOpenVPNConfig(path string) (bool, error) {
	info, err := os.Stat(path)
	if err != nil {
		return false, err
	}
	if !info.Mode().IsRegular() {
		return false, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return false, err
	}
	name := strings.TrimSuffix(filepath.Base(path), ".conf")
	ccd := "/etc/openvpn/ccd-" + name
	status := "/var/log/openvpn/openvpn-status-" + name + ".log"
	if name == "server" {
		ccd = getCcdDir()
		status = "/var/log/openvpn/openvpn-status.log"
	}
	var panelStatus, panelCCD, panelManagement bool
	for _, line := range strings.Split(string(data), "\n") {
		if line == openVPNManagedConfigMarker {
			return true, nil
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		switch fields[0] {
		case "status":
			panelStatus = fields[1] == status
		case "client-config-dir":
			panelCCD = fields[1] == ccd
		case "management":
			panelManagement = len(fields) == 3 && fields[1] == "127.0.0.1"
		}
	}
	// Older cert-only configurations do not carry the panel auth hooks.
	// Require all three generated runtime paths/settings for these files.
	return panelStatus && panelCCD && panelManagement, nil
}

func requirePanelOpenVPNConfigOrAbsent(path string) error {
	owned, err := isPanelOpenVPNConfig(path)
	if os.IsNotExist(err) || owned {
		return nil
	}
	if err != nil {
		return fmt.Errorf("could not check OpenVPN config %s: %w", path, err)
	}
	return fmt.Errorf("OpenVPN config %s belongs to a standalone instance; use another inbound name", path)
}

func panelOpenVPNUnitsForReconcile(inbounds []model.VpnInbound, units []string, standalone map[string]bool) []string {
	known := make(map[string]bool, len(inbounds))
	for i := range inbounds {
		known[ovpnRuntimeName(&inbounds[i])] = true
	}
	var managed []string
	for _, unit := range units {
		if known[unit] && !standalone[unit] {
			managed = append(managed, unit)
		}
	}
	return managed
}
