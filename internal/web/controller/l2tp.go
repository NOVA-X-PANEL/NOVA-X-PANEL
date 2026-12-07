package controller

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/mhsanaei/3x-ui/v3/internal/database"
	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
	"github.com/mhsanaei/3x-ui/v3/internal/web/service"
)

// L2TPController provides HTTP endpoints for managing the L2TP/IPsec
// (strongSwan + xl2tpd) server, mirroring OpenVPNController's routes and
// permission conventions under the "l2tp" RBAC section.
type L2TPController struct {
	BaseController
	l2tpService service.L2TPService
}

// NewL2TPController creates an L2TPController and mounts its routes.
func NewL2TPController(g *gin.RouterGroup) *L2TPController {
	a := &L2TPController{}
	a.initRouter(g)
	return a
}

func (a *L2TPController) initRouter(g *gin.RouterGroup) {
	g.GET("/status", requireAnyPanelPermission(
		panelPermissionRequirement{"l2tp", "read"},
		panelPermissionRequirement{"l2tp", "view"},
		panelPermissionRequirement{"l2tp", "read_simple"},
	), a.status)
	g.POST("/settings", requireOwnerRole(), a.saveSettings)
	g.POST("/install", requireOwnerRole(), a.install)
	g.POST("/client/add", requirePanelPermission("l2tp", "create"), a.addClient)
	g.POST("/client/update", requireAnyPanelPermission(panelPermissionRequirement{"l2tp", "update"}), a.updateClient)
	g.POST("/client/reset", requireAnyPanelPermission(panelPermissionRequirement{"l2tp", "reset_usage"}, panelPermissionRequirement{"l2tp", "resetUsage"}), a.resetTraffic)
	g.POST("/client/del", requireAnyPanelPermission(panelPermissionRequirement{"l2tp", "delete"}), a.delClient)
	g.POST("/client/kill", requireAnyPanelPermission(panelPermissionRequirement{"l2tp", "kill"}), a.killClient)
	g.GET("/client/mobileconfig", requireAnyPanelPermission(
		panelPermissionRequirement{"l2tp", "config"},
		panelPermissionRequirement{"l2tp", "read"},
		panelPermissionRequirement{"l2tp", "view"},
	), a.clientMobileConfig)
	g.GET("/inbounds", requireAnyPanelPermission(
		panelPermissionRequirement{"l2tp", "read"},
		panelPermissionRequirement{"l2tp", "view"},
		panelPermissionRequirement{"l2tp", "read_simple"},
	), a.listInbounds)
	g.POST("/inbounds/add", requireOwnerRole(), a.addInbound)
	g.POST("/inbounds/update", requireOwnerRole(), a.updateInbound)
	g.POST("/inbounds/del", requireOwnerRole(), a.delInbound)
	g.GET("/inbounds/exportData", requireOwnerRole(), a.inboundExportData)
	g.GET("/inbounds/attachCandidates", requireOwnerRole(), a.inboundAttachCandidates)
	g.POST("/inbounds/attach", requireOwnerRole(), a.inboundAttach)
	g.POST("/inbounds/resetTraffic", requireOwnerRole(), a.resetInboundTraffic)
	g.POST("/inbounds/clone", requireOwnerRole(), a.cloneInbound)
	g.GET("/client/ikev2MobileConfig", requireAnyPanelPermission(
		panelPermissionRequirement{"l2tp", "config"},
		panelPermissionRequirement{"l2tp", "read"},
		panelPermissionRequirement{"l2tp", "view"},
	), a.clientIKEv2MobileConfig)
	g.GET("/client/sswan", requireAnyPanelPermission(
		panelPermissionRequirement{"l2tp", "config"},
		panelPermissionRequirement{"l2tp", "read"},
		panelPermissionRequirement{"l2tp", "view"},
	), a.clientSSwan)
	g.GET("/client/ikev2Script", requireAnyPanelPermission(
		panelPermissionRequirement{"l2tp", "config"},
		panelPermissionRequirement{"l2tp", "read"},
		panelPermissionRequirement{"l2tp", "view"},
	), a.clientIKEv2Script)
	g.GET("/client/l2tpScript", requireAnyPanelPermission(
		panelPermissionRequirement{"l2tp", "config"},
		panelPermissionRequirement{"l2tp", "read"},
		panelPermissionRequirement{"l2tp", "view"},
	), a.clientL2TPScript)
	g.POST("/restart", requireOwnerRole(), a.restart)
	g.GET("/log", requireOwnerRole(), a.log)
}

func (a *L2TPController) status(c *gin.Context) {
	scope := panelModuleScope(c, "l2tp", "read")
	status, err := a.l2tpService.GetStatus(scope)
	jsonObj(c, status, err)
}

type l2tpAddForm struct {
	Name          string          `json:"name" form:"name"`
	Password      string          `json:"password" form:"password"`
	TotalGB       int64           `json:"totalGB" form:"totalGB"`
	ExpiryTime    int64           `json:"expiryTime" form:"expiryTime"`
	LimitIP       int             `json:"limitIp" form:"limitIp"`
	OwnerAdminId  int             `json:"ownerAdminId" form:"ownerAdminId"`
	InboundIds    json.RawMessage `json:"inboundIds" form:"inboundIds"`
	InboundIdsCsv string          `json:"inboundIdsCsv" form:"inbound_ids"`
}

// parseInboundIdsInput accepts the entitlement list as a JSON array
// ([1,2]), a comma list ("1,2") or a single id, in JSON or form encoding.
// The second return value reports whether any list was supplied at all.
func parseInboundIdsInput(raw json.RawMessage, csv string) ([]int, bool) {
	parseCsv := func(s string) ([]int, bool) {
		s = strings.TrimSpace(s)
		// The panel UI posts the selection as a JSON array string
		// ("[3,4]") in a form field. gin cannot bind that into the
		// json.RawMessage field (it tries to parse it as []uint8 and
		// fails), so the value lands here via the PostForm fallback —
		// strip one pair of surrounding brackets before splitting, or
		// every token fails to parse and the caller reads an empty
		// (but "supplied") list, silently resetting the entitlement
		// to the default inbound.
		bracketed := false
		if len(s) >= 2 && strings.HasPrefix(s, "[") && strings.HasSuffix(s, "]") {
			bracketed = true
			s = strings.TrimSpace(s[1 : len(s)-1])
		}
		if s == "" {
			// A bare "" means not supplied (false); an explicit "[]"
			// means an empty selection was supplied (true — the caller
			// resets the entitlement to the default inbound).
			return nil, bracketed
		}
		var ids []int
		for _, part := range strings.Split(s, ",") {
			if n, err := strconv.Atoi(strings.TrimSpace(part)); err == nil && n > 0 {
				ids = append(ids, n)
			}
		}
		return ids, true
	}
	if len(raw) > 0 {
		var arr []int
		if err := json.Unmarshal(raw, &arr); err == nil {
			return arr, true
		}
		var single int
		if err := json.Unmarshal(raw, &single); err == nil {
			return []int{single}, true
		}
		return parseCsv(string(raw))
	}
	return parseCsv(csv)
}

func (a *L2TPController) addClient(c *gin.Context) {
	var form l2tpAddForm
	_ = c.ShouldBind(&form)

	name := strings.TrimSpace(form.Name)
	if name == "" {
		name = strings.TrimSpace(c.PostForm("name"))
	}
	if name == "" {
		name = strings.TrimSpace(c.Query("name"))
	}
	password := strings.TrimSpace(form.Password)
	if password == "" {
		password = strings.TrimSpace(c.PostForm("password"))
	}

	scope := panelModuleScope(c, "l2tp", "create")
	ownerAdminId := scope.AdminID
	if scope.IsOwner && form.OwnerAdminId > 0 {
		ownerAdminId = form.OwnerAdminId
	}

	err := a.l2tpService.AddClient(name, password, form.TotalGB, form.ExpiryTime, form.LimitIP, ownerAdminId)
	if err == nil {
		csv := form.InboundIdsCsv
		if csv == "" {
			csv = c.PostForm("inboundIds")
		}
		if ids, supplied := parseInboundIdsInput(form.InboundIds, csv); supplied {
			err = a.l2tpService.SetClientInbounds(name, ids)
		}
	}
	jsonMsg(c, fmt.Sprintf("Client '%s' created successfully", name), err)
}

type l2tpUpdateForm struct {
	Name          string          `json:"name" form:"name"`
	Password      string          `json:"password" form:"password"`
	TotalGB       int64           `json:"totalGB" form:"totalGB"`
	TotalGBAlt    int64           `json:"total_gb" form:"total_gb"`
	ExpiryTime    int64           `json:"expiryTime" form:"expiryTime"`
	ExpiryTimeAlt int64           `json:"expiry_time" form:"expiry_time"`
	LimitIP       int             `json:"limitIp" form:"limitIp"`
	LimitIPAlt    int             `json:"limit_ip" form:"limit_ip"`
	Enable        *bool           `json:"enable" form:"enable"`
	InboundIds    json.RawMessage `json:"inboundIds" form:"inboundIds"`
	InboundIdsCsv string          `json:"inboundIdsCsv" form:"inbound_ids"`
}

func (a *L2TPController) updateClient(c *gin.Context) {
	var form l2tpUpdateForm
	_ = c.ShouldBind(&form)

	name := strings.TrimSpace(form.Name)
	if name == "" {
		name = strings.TrimSpace(c.PostForm("name"))
	}

	scope := panelModuleScope(c, "l2tp", "update")
	if err := a.l2tpService.CanManageClient(scope, name); err != nil {
		pureJsonMsg(c, http.StatusForbidden, false, err.Error())
		return
	}

	password := strings.TrimSpace(form.Password)
	if password == "" {
		password = strings.TrimSpace(c.PostForm("password"))
	}
	totalGB := form.TotalGB
	if totalGB == 0 && form.TotalGBAlt != 0 {
		totalGB = form.TotalGBAlt
	}
	expiryTime := form.ExpiryTime
	if expiryTime == 0 && form.ExpiryTimeAlt != 0 {
		expiryTime = form.ExpiryTimeAlt
	}
	limitIP := form.LimitIP
	if limitIP == 0 && form.LimitIPAlt != 0 {
		limitIP = form.LimitIPAlt
	}

	db := database.GetDB()
	var existingUser model.L2TPUser
	if db != nil && name != "" {
		_ = db.Where("name = ?", name).First(&existingUser)
	}
	enable := existingUser.Enable
	if form.Enable != nil {
		enable = *form.Enable
	} else if enableStr := c.PostForm("enable"); enableStr != "" {
		enable = enableStr == "true" || enableStr == "1"
	}

	err := a.l2tpService.UpdateClient(name, password, totalGB, expiryTime, limitIP, enable)
	if err == nil {
		csv := form.InboundIdsCsv
		if csv == "" {
			csv = c.PostForm("inboundIds")
		}
		if ids, supplied := parseInboundIdsInput(form.InboundIds, csv); supplied {
			err = a.l2tpService.SetClientInbounds(name, ids)
		}
	}
	jsonMsg(c, fmt.Sprintf("Client '%s' updated successfully", name), err)
}

func (a *L2TPController) resetTraffic(c *gin.Context) {
	var form moduleNameForm
	_ = c.ShouldBind(&form)
	name := moduleFormName(c, &form)

	scope := panelModuleScope(c, "l2tp", "reset_usage")
	if err := a.l2tpService.CanManageClient(scope, name); err != nil {
		pureJsonMsg(c, http.StatusForbidden, false, err.Error())
		return
	}
	err := a.l2tpService.ResetClientTraffic(name)
	jsonMsg(c, fmt.Sprintf("Traffic for '%s' reset successfully", name), err)
}

func (a *L2TPController) delClient(c *gin.Context) {
	var form moduleNameForm
	_ = c.ShouldBind(&form)
	name := moduleFormName(c, &form)

	scope := panelModuleScope(c, "l2tp", "delete")
	if err := a.l2tpService.CanManageClient(scope, name); err != nil {
		pureJsonMsg(c, http.StatusForbidden, false, err.Error())
		return
	}
	err := a.l2tpService.DeleteClient(name)
	jsonMsg(c, fmt.Sprintf("Client '%s' deleted", name), err)
}

func (a *L2TPController) killClient(c *gin.Context) {
	var form moduleNameForm
	_ = c.ShouldBind(&form)
	name := moduleFormName(c, &form)

	scope := panelModuleScope(c, "l2tp", "kill")
	if err := a.l2tpService.CanManageClient(scope, name); err != nil {
		pureJsonMsg(c, http.StatusForbidden, false, err.Error())
		return
	}
	err := a.l2tpService.KillClient(name)
	jsonMsg(c, fmt.Sprintf("Client '%s' disconnected", name), err)
}

// clientMobileConfig downloads the Apple .mobileconfig for one client.
func (a *L2TPController) clientMobileConfig(c *gin.Context) {
	name := strings.TrimSpace(c.Query("client"))
	if name == "" {
		name = strings.TrimSpace(c.Query("name"))
	}

	scope := panelModuleScope(c, "l2tp", "config")
	if err := a.l2tpService.CanManageClient(scope, name); err != nil {
		pureJsonMsg(c, http.StatusForbidden, false, err.Error())
		return
	}

	user, err := a.l2tpService.FindUserBySubIdOrEmail(name)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"success": false, "msg": err.Error()})
		return
	}
	conf, err := a.l2tpService.GenerateMobileConfig(user)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"success": false, "msg": err.Error()})
		return
	}
	c.Header("Content-Type", "application/x-apple-aspen-config")
	c.Header("Content-Disposition", fmt.Sprintf("attachment; filename=\"%s.mobileconfig\"", user.Name))
	c.String(http.StatusOK, conf)
}

// --- IPsec inbounds (IKEv2 multi + the single L2TP inbound) ---------------

// listInbounds returns the registry rows for both IPsec kinds, with
// the EFFECTIVE subnet projected onto each row: the stored Subnet is
// usually empty for IPsec rows (the pool lives in the l2tp_subnet
// module setting), so the raw value rendered as "-" on the module page
// while the status API reported the real pool (F4). The edit form
// reads this same endpoint, so a save after opening the editor pins
// the effective value onto the row — semantically identical at save
// time (row-wins resolves to the same pool), and the row's explicit
// value then wins over later module-setting changes by design.
func (a *L2TPController) listInbounds(c *gin.Context) {
	svc := service.NewVpnInboundService()
	var out []model.VpnInbound
	for _, kind := range []string{model.VpnInboundKindIKEv2, model.VpnInboundKindL2TP} {
		rows, err := svc.ListInbounds(kind)
		if err != nil {
			jsonObj(c, nil, err)
			return
		}
		for i := range rows {
			rows[i].Subnet = service.EffectiveVpnInboundSubnet(&rows[i])
		}
		out = append(out, rows...)
	}
	if out == nil {
		out = []model.VpnInbound{}
	}
	jsonObj(c, out, nil)
}

type l2tpInboundForm struct {
	Id         int    `json:"id" form:"id"`
	Kind       string `json:"kind" form:"kind"`
	Name       string `json:"name" form:"name"`
	Remark     string `json:"remark" form:"remark"`
	Port       int    `json:"port" form:"port"`
	Proto      string `json:"proto" form:"proto"`
	Subnet     string `json:"subnet" form:"subnet"`
	RemoteHost string `json:"remoteHost" form:"remoteHost"`
	RemotePort int    `json:"remotePort" form:"remotePort"`
	Settings   string `json:"settings" form:"settings"`
	Enable     *bool  `json:"enable" form:"enable"`
}

func (f *l2tpInboundForm) toModel() *model.VpnInbound {
	ib := &model.VpnInbound{
		Id: f.Id, Kind: strings.TrimSpace(f.Kind), Name: strings.TrimSpace(f.Name),
		Remark: f.Remark, Port: f.Port, Proto: f.Proto, Subnet: f.Subnet,
		RemoteHost: f.RemoteHost, RemotePort: f.RemotePort, Settings: f.Settings,
		Enable: true,
	}
	if f.Enable != nil {
		ib.Enable = *f.Enable
	}
	return ib
}

// resyncAfterInboundChange queues a re-render of the shared strongSwan
// stack after a registry change. The re-render used to run inline and
// could hang the request on a degraded host even though the registry
// change had already committed; it now goes through the durable sync
// queue and converges in the background.
func (a *L2TPController) resyncAfterInboundChange(kind string, inboundId int) error {
	return service.EnqueueVpnDaemonResync(kind, inboundId)
}

func (a *L2TPController) addInbound(c *gin.Context) {
	var form l2tpInboundForm
	_ = c.ShouldBind(&form)
	ib := form.toModel()
	if ib.Kind != model.VpnInboundKindIKEv2 && ib.Kind != model.VpnInboundKindL2TP {
		pureJsonMsg(c, http.StatusBadRequest, false, "kind must be ikev2 or l2tp")
		return
	}
	// The registry refuses a second L2TP inbound; surface that error.
	if err := service.NewVpnInboundService().CreateInbound(ib); err != nil {
		jsonMsg(c, "", err)
		return
	}
	err := a.resyncAfterInboundChange(ib.Kind, ib.Id)
	jsonMsg(c, fmt.Sprintf("Inbound '%s' created successfully", ib.Name), err)
}

func (a *L2TPController) updateInbound(c *gin.Context) {
	var form l2tpInboundForm
	_ = c.ShouldBind(&form)
	ib := form.toModel()
	if ib.Id <= 0 {
		if idStr := c.PostForm("id"); idStr != "" {
			ib.Id, _ = strconv.Atoi(idStr)
		}
	}
	if err := service.NewVpnInboundService().UpdateInbound(ib); err != nil {
		jsonMsg(c, "", err)
		return
	}
	err := a.resyncAfterInboundChange(ib.Kind, ib.Id)
	jsonMsg(c, "Inbound updated successfully", err)
}

func (a *L2TPController) delInbound(c *gin.Context) {
	var form struct {
		Id int `json:"id" form:"id"`
	}
	_ = c.ShouldBind(&form)
	id := form.Id
	if id <= 0 {
		id, _ = strconv.Atoi(c.PostForm("id"))
	}
	if id <= 0 {
		id, _ = strconv.Atoi(c.Query("id"))
	}
	if err := service.NewVpnInboundService().DeleteInbound(id); err != nil {
		jsonMsg(c, "", err)
		return
	}
	err := a.resyncAfterInboundChange(model.VpnInboundKindL2TP, id)
	jsonMsg(c, "Inbound deleted successfully", err)
}

// --- unified row-menu actions (export / attach / reset / clone) ----------

// vpnActionKind resolves the IPsec kind (ikev2 or l2tp) of a registry
// row for the row-menu actions; the row itself is authoritative.
func (a *L2TPController) vpnActionKind(c *gin.Context, id int) (string, bool) {
	ib, err := service.NewVpnInboundService().GetInbound(id)
	if err != nil || ib == nil {
		jsonObj(c, nil, fmt.Errorf("inbound %d not found", id))
		return "", false
	}
	return ib.Kind, true
}

func (a *L2TPController) inboundExportData(c *gin.Context) {
	id := vpnInboundIdFromRequest(c, 0)
	kind, ok := a.vpnActionKind(c, id)
	if !ok {
		return
	}
	vpnInboundExportData(c, kind, "", id)
}

func (a *L2TPController) inboundAttachCandidates(c *gin.Context) {
	id := vpnInboundIdFromRequest(c, 0)
	kind, ok := a.vpnActionKind(c, id)
	if !ok {
		return
	}
	vpnInboundAttachCandidates(c, kind, "", id)
}

func (a *L2TPController) inboundAttach(c *gin.Context) {
	var form vpnInboundAttachForm
	_ = c.ShouldBind(&form)
	id := vpnInboundIdFromRequest(c, form.Id)
	kind, ok := a.vpnActionKind(c, id)
	if !ok {
		return
	}
	vpnInboundAttach(c, kind, "", form)
}

func (a *L2TPController) resetInboundTraffic(c *gin.Context) {
	var form vpnInboundIdForm
	_ = c.ShouldBind(&form)
	id := vpnInboundIdFromRequest(c, form.Id)
	kind, ok := a.vpnActionKind(c, id)
	if !ok {
		return
	}
	vpnInboundResetTraffic(c, kind, "", id)
}

func (a *L2TPController) cloneInbound(c *gin.Context) {
	var form vpnInboundCloneForm
	_ = c.ShouldBind(&form)
	id := vpnInboundIdFromRequest(c, form.Id)
	kind, ok := a.vpnActionKind(c, id)
	if !ok {
		return
	}
	clone, err := service.NewVpnInboundActionService().CloneInbound(kind, "", form.Name, id, form.Port)
	if err != nil {
		jsonMsg(c, "Failed to clone inbound", err)
		return
	}
	err = a.resyncAfterInboundChange(clone.Kind, clone.Id)
	jsonMsgObj(c, fmt.Sprintf("Inbound '%s' cloned successfully", clone.Name), clone, err)
}

// --- per-client IPsec delivery artifacts -----------------------------------

// resolveArtifactUser applies the caller's scope and loads the client row
// for the artifact endpoints.
func (a *L2TPController) resolveArtifactUser(c *gin.Context) (*model.L2TPUser, bool) {
	name := strings.TrimSpace(c.Query("name"))
	if name == "" {
		name = strings.TrimSpace(c.Query("client"))
	}
	scope := panelModuleScope(c, "l2tp", "config")
	if err := a.l2tpService.CanManageClient(scope, name); err != nil {
		pureJsonMsg(c, http.StatusForbidden, false, err.Error())
		return nil, false
	}
	user, err := a.l2tpService.FindUserBySubIdOrEmail(name)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"success": false, "msg": err.Error()})
		return nil, false
	}
	return user, true
}

func downloadText(c *gin.Context, filename, contentType, body string) {
	c.Header("Content-Type", contentType)
	c.Header("Content-Disposition", fmt.Sprintf("attachment; filename=\"%s\"", filename))
	c.String(http.StatusOK, body)
}

// clientIKEv2MobileConfig downloads the IKEv2 .mobileconfig for one client
// on one IKEv2 inbound (?name=&inbound=<id|name>, default inbound if empty).
func (a *L2TPController) clientIKEv2MobileConfig(c *gin.Context) {
	user, ok := a.resolveArtifactUser(c)
	if !ok {
		return
	}
	ib, err := a.l2tpService.ResolveIPSecInbound(model.VpnInboundKindIKEv2, c.Query("inbound"))
	if err != nil || ib == nil {
		c.JSON(http.StatusBadRequest, gin.H{"success": false, "msg": "IKEv2 inbound not found"})
		return
	}
	conf, err := a.l2tpService.GenerateIKEv2MobileConfigFor(user, ib)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"success": false, "msg": err.Error()})
		return
	}
	downloadText(c, fmt.Sprintf("%s-%s.mobileconfig", user.Name, ib.Name), "application/x-apple-aspen-config", conf)
}

// clientSSwan downloads the strongSwan Android JSON profile for one client.
func (a *L2TPController) clientSSwan(c *gin.Context) {
	user, ok := a.resolveArtifactUser(c)
	if !ok {
		return
	}
	ib, err := a.l2tpService.ResolveIPSecInbound(model.VpnInboundKindIKEv2, c.Query("inbound"))
	if err != nil || ib == nil {
		c.JSON(http.StatusBadRequest, gin.H{"success": false, "msg": "IKEv2 inbound not found"})
		return
	}
	profile, err := a.l2tpService.GenerateSSwanProfileFor(user, ib)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"success": false, "msg": err.Error()})
		return
	}
	downloadText(c, fmt.Sprintf("%s-%s.sswan", user.Name, ib.Name), "application/json", profile)
}

// clientIKEv2Script downloads the Windows IKEv2 PowerShell setup script.
func (a *L2TPController) clientIKEv2Script(c *gin.Context) {
	user, ok := a.resolveArtifactUser(c)
	if !ok {
		return
	}
	ib, err := a.l2tpService.ResolveIPSecInbound(model.VpnInboundKindIKEv2, c.Query("inbound"))
	if err != nil || ib == nil {
		c.JSON(http.StatusBadRequest, gin.H{"success": false, "msg": "IKEv2 inbound not found"})
		return
	}
	script, err := a.l2tpService.GenerateIKEv2ScriptFor(user, ib)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"success": false, "msg": err.Error()})
		return
	}
	downloadText(c, fmt.Sprintf("%s-%s-ikev2.ps1", user.Name, ib.Name), "text/plain; charset=utf-8", script)
}

// clientL2TPScript downloads the Windows L2TP PowerShell setup script.
func (a *L2TPController) clientL2TPScript(c *gin.Context) {
	user, ok := a.resolveArtifactUser(c)
	if !ok {
		return
	}
	script, err := a.l2tpService.GenerateL2TPScriptFor(user)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"success": false, "msg": err.Error()})
		return
	}
	downloadText(c, fmt.Sprintf("%s-l2tp.ps1", user.Name), "text/plain; charset=utf-8", script)
}

func (a *L2TPController) restart(c *gin.Context) {
	err := a.l2tpService.RestartService()
	jsonMsg(c, "L2TP service restarted successfully", err)
}

type l2tpSettingsForm struct {
	RemoteHost string `json:"remote_host" form:"remote_host"`
	PSK        string `json:"psk" form:"psk"`
	Subnet     string `json:"subnet" form:"subnet"`
	DNS1       string `json:"dns1" form:"dns1"`
	DNS2       string `json:"dns2" form:"dns2"`
}

func (a *L2TPController) saveSettings(c *gin.Context) {
	var form l2tpSettingsForm
	_ = c.ShouldBind(&form)
	if form.RemoteHost == "" {
		form.RemoteHost = c.PostForm("remote_host")
	}
	if form.PSK == "" {
		form.PSK = c.PostForm("psk")
	}
	err := a.l2tpService.SaveSettings(form.RemoteHost, form.PSK, form.Subnet, form.DNS1, form.DNS2)
	jsonMsg(c, "L2TP settings saved successfully", err)
}

func (a *L2TPController) install(c *gin.Context) {
	err := a.l2tpService.AutoInstallL2TP()
	jsonMsg(c, "L2TP installed and initialized successfully", err)
}

func (a *L2TPController) log(c *gin.Context) {
	logContent, err := a.l2tpService.GetLog()
	jsonObj(c, gin.H{"log": logContent}, err)
}
