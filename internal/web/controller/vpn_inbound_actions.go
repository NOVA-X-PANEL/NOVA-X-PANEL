package controller

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/mhsanaei/3x-ui/v3/internal/web/service"
)

// Shared handlers behind the unified Inbounds page's VPN row menu
// (Export All URLs / — Subscription, Reset Traffic, Clone support
// reads, Attach Existing Clients). Each module controller mounts them
// under its own /inbounds/* routes with owner-only access, mirroring
// the inbound create/update/delete endpoints; the per-kind daemon sync
// after a clone stays in the module controllers themselves.

type vpnInboundIdForm struct {
	Id    int    `json:"id" form:"id"`
	Scope string `json:"scope" form:"scope"`
}

type vpnInboundAttachForm struct {
	Id    int      `json:"id" form:"id"`
	Scope string   `json:"scope" form:"scope"`
	Names []string `json:"names" form:"names"`
}

type vpnInboundCloneForm struct {
	Id    int    `json:"id" form:"id"`
	Scope string `json:"scope" form:"scope"`
	Name  string `json:"name" form:"name"`
	Port  int    `json:"port" form:"port"`
}

// vpnInboundIdFromRequest reads the inbound id from a bound form,
// falling back to the form/query parameters (the module endpoints
// accept both JSON and form posts).
func vpnInboundIdFromRequest(c *gin.Context, bound int) int {
	if bound > 0 {
		return bound
	}
	for _, raw := range []string{c.PostForm("id"), c.Query("id")} {
		if id, err := strconv.Atoi(strings.TrimSpace(raw)); err == nil && id > 0 {
			return id
		}
	}
	return 0
}

// vpnInboundExportData serves the entitled users of one inbound with
// their subscription URL and per-inbound profile/config URL — the data
// behind the row menu's two Export actions.
func vpnInboundExportData(c *gin.Context, kind, scope string, id int) {
	svc := service.NewVpnInboundActionService()
	ib, users, err := svc.EntitledUsers(kind, scope, id)
	if err != nil {
		jsonObj(c, nil, err)
		return
	}
	settingService := service.SettingService{}
	entries := []gin.H{}
	for _, u := range users {
		if u.SubId == "" {
			continue
		}
		subUrl := settingService.BuildFullSubURL(c.Request.Host, u.SubId)
		if subUrl == "" {
			continue
		}
		entries = append(entries, gin.H{
			"name":      u.Name,
			"subId":     u.SubId,
			"subUrl":    subUrl,
			"configUrl": subUrl + service.ProfileURLSuffix(kind, ib),
			"infoUrl":   subUrl + "?format=info",
		})
	}
	jsonObj(c, gin.H{"users": entries}, nil)
}

// vpnInboundAttachCandidates serves the attach picker's rows: the
// kind's users not yet entitled to the inbound.
func vpnInboundAttachCandidates(c *gin.Context, kind, scope string, id int) {
	candidates, err := service.NewVpnInboundActionService().AttachCandidates(kind, scope, id)
	if err != nil {
		jsonObj(c, nil, err)
		return
	}
	if candidates == nil {
		candidates = []service.VpnInboundUser{}
	}
	jsonObj(c, candidates, nil)
}

// vpnInboundAttach applies an attach-picker submission.
func vpnInboundAttach(c *gin.Context, kind, scope string, form vpnInboundAttachForm) {
	id := vpnInboundIdFromRequest(c, form.Id)
	result, err := service.NewVpnInboundActionService().AttachUsers(kind, scope, id, form.Names)
	if err != nil {
		jsonObj(c, nil, err)
		return
	}
	jsonObj(c, result, nil)
}

// vpnInboundResetTraffic zeroes the counters of every user entitled to
// the inbound.
func vpnInboundResetTraffic(c *gin.Context, kind, scope string, id int) {
	n, err := service.NewVpnInboundActionService().ResetInboundTraffic(kind, scope, id)
	if err != nil {
		jsonMsg(c, "Failed to reset traffic", err)
		return
	}
	jsonMsgObj(c, fmt.Sprintf("Traffic reset for %d client(s)", n), gin.H{"reset": n}, nil)
}
