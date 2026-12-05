package controller

import (
	"github.com/gin-gonic/gin"
	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
	"github.com/mhsanaei/3x-ui/v3/internal/web/service"
	"github.com/mhsanaei/3x-ui/v3/internal/web/session"
)

// UnifiedInboundController serves the merged inbound list behind the
// Inbounds page: Xray inbounds and the standalone VPN modules' registry
// rows in ONE list, each entry tagged with its kind (Ovira's model).
// It is a read-only aggregation — creation/update/delete of VPN rows
// still dispatch to the modules' own /inbounds endpoints, and Xray rows
// keep their existing endpoints.
type UnifiedInboundController struct {
	BaseController
	svc *service.UnifiedInboundService
}

// NewUnifiedInboundController creates the controller; routes are mounted
// by APIController next to the inbounds group.
func NewUnifiedInboundController() *UnifiedInboundController {
	return &UnifiedInboundController{svc: service.NewUnifiedInboundService()}
}

// vpnKindVisibility resolves which VPN kinds the caller may see, using
// exactly the scope resolution of each module's own /inbounds list
// endpoint: a kind is visible when the caller holds that module's read
// grant (owner and full-access tokens resolve to Mode 2). The IPsec
// kinds share the "l2tp" section, mirroring L2TPController.
func (a *UnifiedInboundController) vpnKindVisibility(c *gin.Context) map[string]bool {
	visible := map[string]bool{}
	if panelModuleScope(c, "openvpn", "read").Mode > 0 {
		visible[model.VpnInboundKindOpenVPN] = true
	}
	if panelModuleScope(c, "openconnect", "read").Mode > 0 {
		visible[model.VpnInboundKindOpenConnect] = true
	}
	if panelModuleScope(c, "l2tp", "read").Mode > 0 {
		visible[model.VpnInboundKindIKEv2] = true
		visible[model.VpnInboundKindL2TP] = true
	}
	return visible
}

// inboundScope mirrors InboundController.inboundScope: a missing session
// (unit mounts, API-token callers) keeps full access.
func (a *UnifiedInboundController) inboundScope(c *gin.Context) service.InboundAccessScope {
	user := session.GetLoginUser(c)
	if user == nil {
		return service.InboundAccessScope{All: true}
	}
	return service.InboundAccessScopeForAdmin(user)
}

// list returns the merged inbound list (Xray rows + visible VPN rows).
func (a *UnifiedInboundController) list(c *gin.Context) {
	entries, err := a.svc.ListUnifiedInbounds(a.inboundScope(c), a.vpnKindVisibility(c))
	if err != nil {
		jsonObj(c, nil, err)
		return
	}
	jsonObj(c, entries, nil)
}
