package controller

import (
	"encoding/json"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
	"github.com/mhsanaei/3x-ui/v3/internal/web/service"
	"github.com/mhsanaei/3x-ui/v3/internal/web/session"
)

// panelModuleScope resolves the caller's access scope for one RBAC section
// (e.g. "openconnect", "l2tp") and one permission inside it. It is the
// shared twin of OpenVPNController.openvpnScope: owner role and full-access
// API tokens get Mode 2 (all), scoped role grants resolve to Mode 1 (own) or
// Mode 2 (all), and anything else is Mode 0 (none).
func panelModuleScope(c *gin.Context, section string, permission string) service.VPNAccessScope {
	if c.GetBool("api_authed") && c.GetInt("api_token_admin_id") <= 0 {
		return service.VPNAccessScope{Mode: 2, IsOwner: true}
	}
	user := moduleLoginUser(c)
	if user == nil && gin.Mode() == gin.TestMode {
		return service.VPNAccessScope{Mode: 2, IsOwner: true}
	}
	if user == nil {
		return service.VPNAccessScope{Mode: 0}
	}

	role, err := adminRoleOf(user)
	if err != nil {
		return service.VPNAccessScope{AdminID: user.Id, Mode: 0}
	}
	if role.OwnerRole {
		return service.VPNAccessScope{AdminID: user.Id, Mode: 2, IsOwner: true}
	}

	var root map[string]any
	if err := json.Unmarshal([]byte(role.PermissionsJSON), &root); err != nil {
		return service.VPNAccessScope{AdminID: user.Id, Mode: 0}
	}

	sectionPerms, ok := root[section].(map[string]any)
	if !ok {
		return service.VPNAccessScope{AdminID: user.Id, Mode: 0}
	}

	val, exists := sectionPerms[permission]
	if !exists {
		for _, k := range permissionKeys(permission) {
			if v, ok := sectionPerms[k]; ok {
				val = v
				exists = true
				break
			}
		}
	}

	mode := 0
	if exists {
		switch v := val.(type) {
		case bool:
			if v {
				mode = 2
			}
		case string:
			switch strings.ToLower(strings.TrimSpace(v)) {
			case "all":
				mode = 2
			case "own":
				mode = 1
			case "true", "1", "yes":
				mode = 2
			}
		case map[string]any:
			if sc, ok := v["scope"]; ok {
				switch s := sc.(type) {
				case float64:
					mode = int(s)
				case int:
					mode = s
				case string:
					if s == "all" || s == "2" {
						mode = 2
					} else if s == "own" || s == "1" {
						mode = 1
					}
				}
			}
		case float64:
			mode = int(v)
		case int:
			mode = v
		}
	}

	return service.VPNAccessScope{
		AdminID: user.Id,
		Mode:    mode,
		IsOwner: false,
	}
}

// moduleLoginUser mirrors OpenVPNController.loginUser for the shared helper.
func moduleLoginUser(c *gin.Context) *model.User {
	var user *model.User
	func() {
		defer func() {
			if recover() != nil {
				user = nil
			}
		}()
		if c.GetBool("api_authed") {
			if tokenAdmin := apiTokenAdmin(c); tokenAdmin != nil {
				user = tokenAdmin
				return
			}
		}
		user = session.GetLoginUser(c)
	}()
	return user
}
