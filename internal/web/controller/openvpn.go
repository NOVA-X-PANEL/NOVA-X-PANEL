package controller

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/mhsanaei/3x-ui/v3/internal/database"
	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
	"github.com/mhsanaei/3x-ui/v3/internal/web/service"
	"github.com/mhsanaei/3x-ui/v3/internal/web/session"
)

// OpenVPNController provides HTTP endpoints for managing OpenVPN server, accounting, and clients.
type OpenVPNController struct {
	BaseController
	openvpnService service.OpenVPNService
}

// NewOpenVPNController creates an OpenVPNController and mounts its routes.
func NewOpenVPNController(g *gin.RouterGroup) *OpenVPNController {
	a := &OpenVPNController{}
	a.initRouter(g)
	return a
}

func (a *OpenVPNController) initRouter(g *gin.RouterGroup) {
	g.GET("/status", requireAnyPanelPermission(
		panelPermissionRequirement{"openvpn", "read"},
		panelPermissionRequirement{"openvpn", "view"},
		panelPermissionRequirement{"openvpn", "read_simple"},
	), a.status)
	g.POST("/settings", requireOwnerRole(), a.saveSettings)
	g.GET("/sub-domain", requireOwnerRole(), a.getSubDomain)
	g.POST("/install", requireOwnerRole(), a.install)
	g.POST("/client/add", requirePanelPermission("openvpn", "create"), a.addClient)
	g.POST("/client/update", requireAnyPanelPermission(panelPermissionRequirement{"openvpn", "update"}), a.updateClient)
	g.POST("/client/reset", requireAnyPanelPermission(panelPermissionRequirement{"openvpn", "reset_usage"}, panelPermissionRequirement{"openvpn", "resetUsage"}), a.resetTraffic)
	g.POST("/client/del", requireAnyPanelPermission(panelPermissionRequirement{"openvpn", "delete"}), a.delClient)
	g.POST("/client/kill", requireAnyPanelPermission(panelPermissionRequirement{"openvpn", "kill"}), a.killClient)
	g.GET("/client/config", requireAnyPanelPermission(
		panelPermissionRequirement{"openvpn", "config"},
		panelPermissionRequirement{"openvpn", "read"},
		panelPermissionRequirement{"openvpn", "view"},
	), a.clientConfig)
	g.GET("/client/generic-config", requireAnyPanelPermission(
		panelPermissionRequirement{"openvpn", "config"},
		panelPermissionRequirement{"openvpn", "read"},
		panelPermissionRequirement{"openvpn", "view"},
	), a.genericConfig)
	g.POST("/restart", requireOwnerRole(), a.restart)
	g.GET("/log", requireOwnerRole(), a.log)
	g.GET("/inbounds", requireAnyPanelPermission(
		panelPermissionRequirement{"openvpn", "read"},
		panelPermissionRequirement{"openvpn", "view"},
		panelPermissionRequirement{"openvpn", "read_simple"},
	), a.listInbounds)
	g.POST("/inbounds/add", requireOwnerRole(), a.addInbound)
	g.POST("/inbounds/update", requireOwnerRole(), a.updateInbound)
	g.POST("/inbounds/del", requireOwnerRole(), a.delInbound)
	g.GET("/inbounds/exportData", requireOwnerRole(), a.inboundExportData)
	g.GET("/inbounds/attachCandidates", requireOwnerRole(), a.inboundAttachCandidates)
	g.POST("/inbounds/attach", requireOwnerRole(), a.inboundAttach)
	g.POST("/inbounds/resetTraffic", requireOwnerRole(), a.resetInboundTraffic)
	g.POST("/inbounds/clone", requireOwnerRole(), a.cloneInbound)
	g.GET("/config", requireOwnerRole(), a.inboundConfig)
	g.POST("/replaceCert", requireAnyPanelPermission(panelPermissionRequirement{"openvpn", "update"}), a.replaceCert)
}

func (a *OpenVPNController) openvpnScope(c *gin.Context, permission string) service.OpenVPNAccessScope {
	if c.GetBool("api_authed") && c.GetInt("api_token_admin_id") <= 0 {
		return service.OpenVPNAccessScope{Mode: 2, IsOwner: true}
	}
	user := a.loginUser(c)
	if user == nil && gin.Mode() == gin.TestMode {
		return service.OpenVPNAccessScope{Mode: 2, IsOwner: true}
	}
	if user == nil {
		return service.OpenVPNAccessScope{Mode: 0}
	}

	role, err := adminRoleOf(user)
	if err != nil {
		return service.OpenVPNAccessScope{AdminID: user.Id, Mode: 0}
	}
	if role.OwnerRole {
		return service.OpenVPNAccessScope{AdminID: user.Id, Mode: 2, IsOwner: true}
	}

	var root map[string]any
	if err := json.Unmarshal([]byte(role.PermissionsJSON), &root); err != nil {
		return service.OpenVPNAccessScope{AdminID: user.Id, Mode: 0}
	}

	ovpnPerms, ok := root["openvpn"].(map[string]any)
	if !ok {
		return service.OpenVPNAccessScope{AdminID: user.Id, Mode: 0}
	}

	val, exists := ovpnPerms[permission]
	if !exists {
		for _, k := range permissionKeys(permission) {
			if v, ok := ovpnPerms[k]; ok {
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

	return service.OpenVPNAccessScope{
		AdminID: user.Id,
		Mode:    mode,
		IsOwner: false,
	}
}

func (a *OpenVPNController) loginUser(c *gin.Context) *model.User {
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

func (a *OpenVPNController) status(c *gin.Context) {
	scope := a.openvpnScope(c, "read")
	status, err := a.openvpnService.GetStatusForInbound(strings.TrimSpace(c.Query("inbound")), scope)
	jsonObj(c, status, err)
}

type openVPNAddForm struct {
	Name         string `json:"name" form:"name"`
	Password     string `json:"password" form:"password"`
	TotalGB      int64  `json:"totalGB" form:"totalGB"`
	ExpiryTime   int64  `json:"expiryTime" form:"expiryTime"`
	LimitIP      int    `json:"limitIp" form:"limitIp"`
	OwnerAdminId int    `json:"ownerAdminId" form:"ownerAdminId"`
	// InboundIds accepts a JSON array string ("[1,2]") or a comma list
	// ("1,2"); StaticIp optionally pins the client's tunnel address.
	InboundIds inboundIdsValue `json:"inboundIds" form:"inboundIds"`
	StaticIp   string          `json:"staticIp" form:"staticIp"`
}

// inboundIdsValue is the inboundIds form value: it accepts the string
// encodings ("[1,2]" / "1,2") AND a real JSON array ([1,2] or
// ["1","2"]). gin's binding silently drops a JSON array bound to a
// plain string field (the bind error is ignored by the handlers), so
// an array request used to skip the entitlement step entirely and
// report success — the F7 array-form variant. The stored normal form
// is the "[1,2]" string NormalizeInboundIdsInput already parses, so
// arrays are normalised to it here.
type inboundIdsValue string

func (v *inboundIdsValue) UnmarshalJSON(data []byte) error {
	var s string
	if err := json.Unmarshal(data, &s); err == nil {
		*v = inboundIdsValue(s)
		return nil
	}
	var nums []int
	if err := json.Unmarshal(data, &nums); err == nil {
		// An explicit empty array still resets to the default (the
		// "[...]" string form "[]" does the same in
		// applyClientEntitlement); FormatInboundIds would collapse it
		// to "", which reads as "not supplied".
		if len(nums) == 0 {
			*v = "[]"
			return nil
		}
		*v = inboundIdsValue(model.FormatInboundIds(nums))
		return nil
	}
	var strs []string
	if err := json.Unmarshal(data, &strs); err != nil {
		return err
	}
	var ids []int
	for _, st := range strs {
		n, err := strconv.Atoi(strings.TrimSpace(st))
		if err != nil || n <= 0 {
			return fmt.Errorf("invalid inbound id %q", st)
		}
		ids = append(ids, n)
	}
	if len(ids) == 0 {
		*v = "[]"
		return nil
	}
	*v = inboundIdsValue(model.FormatInboundIds(ids))
	return nil
}

func (a *OpenVPNController) addClient(c *gin.Context) {
	var form openVPNAddForm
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

	scope := a.openvpnScope(c, "create")
	ownerAdminId := scope.AdminID
	if scope.IsOwner && form.OwnerAdminId > 0 {
		ownerAdminId = form.OwnerAdminId
	}

	err := a.openvpnService.AddClient(name, password, form.TotalGB, form.ExpiryTime, form.LimitIP, ownerAdminId)
	if err != nil {
		// The message must not claim success: jsonMsg reports
		// success:false for a non-nil error while prefixing the given
		// message, so "created successfully" lied on every failure
		// (F7 — reproduced: the stack-gate failure and the
		// entitlement failure below both came back as
		// "created successfully (...)").
		jsonMsg(c, fmt.Sprintf("failed to create client '%s'", name), err)
		return
	}
	if string(form.InboundIds) != "" || form.StaticIp != "" {
		if err := a.applyClientEntitlement(c, name, string(form.InboundIds), form.StaticIp); err != nil {
			// The row IS created at this point; only the entitlement
			// step failed. Say so plainly instead of reporting the
			// create itself as failed — the client exists and the
			// message must not claim otherwise.
			jsonMsg(c, fmt.Sprintf("Client '%s' created, but applying the inbound entitlement failed", name), err)
			return
		}
	}
	jsonMsg(c, fmt.Sprintf("Client '%s' created successfully", name), nil)
}

// applyClientEntitlement normalises and persists a client's inbound
// entitlement / static IP from the add/update forms. Fields absent from
// the request leave the stored values untouched (update semantics).
//
// The entitlement follows the cross-module rule (OpenConnect/L2TP): an
// EMPTY inboundIds value means "not supplied — keep the stored
// entitlement", in every encoding. Key presence alone must not count as
// supplied: the panel UI posts form-encoded and always includes the key,
// so presence-based detection silently reset a client's entitlement to
// the default inbound on any edit that left the picker empty. An
// explicit "[]" still resets to the default (it normalises to "").
// The static IP keeps presence semantics so the edit form can clear it.
func (a *OpenVPNController) applyClientEntitlement(c *gin.Context, name, inboundIdsRaw, staticIp string) error {
	hasIds := strings.TrimSpace(inboundIdsRaw) != ""
	_, hasIp := c.GetPostForm("staticIp")
	if c.ContentType() == "application/json" && staticIp != "" {
		hasIp = true
	}
	if !hasIds && !hasIp {
		return nil
	}
	stored, err := service.NormalizeInboundIdsInput(inboundIdsRaw)
	if err != nil {
		return err
	}
	return a.openvpnService.UpdateClientEntitlement(name, stored, staticIp, hasIds, hasIp)
}

type openVPNUpdateForm struct {
	Name          string          `json:"name" form:"name"`
	Password      string          `json:"password" form:"password"`
	TotalGB       int64           `json:"totalGB" form:"totalGB"`
	TotalGBAlt    int64           `json:"total_gb" form:"total_gb"`
	ExpiryTime    int64           `json:"expiryTime" form:"expiryTime"`
	ExpiryTimeAlt int64           `json:"expiry_time" form:"expiry_time"`
	LimitIP       int             `json:"limitIp" form:"limitIp"`
	LimitIPAlt    int             `json:"limit_ip" form:"limit_ip"`
	Enable        *bool           `json:"enable" form:"enable"`
	InboundIds    inboundIdsValue `json:"inboundIds" form:"inboundIds"`
	StaticIp      string          `json:"staticIp" form:"staticIp"`
}

func (a *OpenVPNController) updateClient(c *gin.Context) {
	var form openVPNUpdateForm
	_ = c.ShouldBind(&form)

	name := strings.TrimSpace(form.Name)
	if name == "" {
		name = strings.TrimSpace(c.PostForm("name"))
	}

	scope := a.openvpnScope(c, "update")
	if err := a.openvpnService.CanManageClient(scope, name); err != nil {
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
	var existingUser model.OpenVPNUser
	if db != nil && name != "" {
		_ = db.Where("name = ?", name).First(&existingUser)
	}

	enable := existingUser.Enable
	if form.Enable != nil {
		enable = *form.Enable
	} else if enableStr := c.PostForm("enable"); enableStr != "" {
		enable = enableStr == "true" || enableStr == "1"
	}

	err := a.openvpnService.UpdateClient(name, password, totalGB, expiryTime, limitIP, enable)
	if err == nil {
		err = a.applyClientEntitlement(c, name, string(form.InboundIds), form.StaticIp)
	}
	jsonMsg(c, fmt.Sprintf("Client '%s' updated successfully", name), err)
}

type openVPNNameForm struct {
	Name string `json:"name" form:"name"`
}

func (a *OpenVPNController) resetTraffic(c *gin.Context) {
	var form openVPNNameForm
	_ = c.ShouldBind(&form)
	name := strings.TrimSpace(form.Name)
	if name == "" {
		name = strings.TrimSpace(c.PostForm("name"))
	}
	if name == "" {
		name = strings.TrimSpace(c.Query("name"))
	}

	scope := a.openvpnScope(c, "reset_usage")
	if err := a.openvpnService.CanManageClient(scope, name); err != nil {
		pureJsonMsg(c, http.StatusForbidden, false, err.Error())
		return
	}

	err := a.openvpnService.ResetClientTraffic(name)
	jsonMsg(c, fmt.Sprintf("Traffic for '%s' reset successfully", name), err)
}

func (a *OpenVPNController) delClient(c *gin.Context) {
	var form openVPNNameForm
	_ = c.ShouldBind(&form)
	name := strings.TrimSpace(form.Name)
	if name == "" {
		name = strings.TrimSpace(c.PostForm("name"))
	}
	if name == "" {
		name = strings.TrimSpace(c.Query("name"))
	}

	scope := a.openvpnScope(c, "delete")
	if err := a.openvpnService.CanManageClient(scope, name); err != nil {
		pureJsonMsg(c, http.StatusForbidden, false, err.Error())
		return
	}

	err := a.openvpnService.DeleteClient(name)
	jsonMsg(c, fmt.Sprintf("Client '%s' deleted", name), err)
}

func (a *OpenVPNController) killClient(c *gin.Context) {
	var form openVPNNameForm
	_ = c.ShouldBind(&form)
	name := strings.TrimSpace(form.Name)
	if name == "" {
		name = strings.TrimSpace(c.PostForm("name"))
	}
	if name == "" {
		name = strings.TrimSpace(c.Query("name"))
	}

	scope := a.openvpnScope(c, "kill")
	if err := a.openvpnService.CanManageClient(scope, name); err != nil {
		pureJsonMsg(c, http.StatusForbidden, false, err.Error())
		return
	}

	err := a.openvpnService.KillClient(name)
	jsonMsg(c, fmt.Sprintf("Client '%s' disconnected", name), err)
}

func (a *OpenVPNController) clientConfig(c *gin.Context) {
	name := strings.TrimSpace(c.Query("client"))
	if name == "" {
		name = strings.TrimSpace(c.Query("name"))
	}

	scope := a.openvpnScope(c, "config")
	if err := a.openvpnService.CanManageClient(scope, name); err != nil {
		pureJsonMsg(c, http.StatusForbidden, false, err.Error())
		return
	}
	remoteIP := strings.TrimSpace(c.Query("ip"))
	portStr := strings.TrimSpace(c.Query("port"))
	port := 0
	if portStr != "" {
		port, _ = strconv.Atoi(portStr)
	}
	asRaw := c.Query("raw") == "true"
	inlineAuth := c.Query("inline") == "1" || c.Query("inline") == "true"

	config, err := a.openvpnService.GetClientConfig(name, remoteIP, port, inlineAuth)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"success": false, "msg": err.Error()})
		return
	}

	if asRaw {
		jsonObj(c, gin.H{"config": config, "filename": fmt.Sprintf("%s.ovpn", name)}, nil)
		return
	}

	c.Header("Content-Type", "application/x-openvpn-profile")
	c.Header("Content-Disposition", fmt.Sprintf("attachment; filename=\"%s.ovpn\"", name))
	c.String(http.StatusOK, config)
}

func (a *OpenVPNController) genericConfig(c *gin.Context) {
	remoteIP := strings.TrimSpace(c.Query("ip"))
	portStr := strings.TrimSpace(c.Query("port"))
	port := 0
	if portStr != "" {
		port, _ = strconv.Atoi(portStr)
	}

	config, err := a.openvpnService.GetGenericClientConfig(remoteIP, port)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"success": false, "msg": err.Error()})
		return
	}

	c.Header("Content-Type", "application/x-openvpn-profile")
	c.Header("Content-Disposition", "attachment; filename=\"generic.ovpn\"")
	c.String(http.StatusOK, config)
}

func (a *OpenVPNController) restart(c *gin.Context) {
	err := a.openvpnService.RestartService()
	jsonMsg(c, "OpenVPN service restarted successfully", err)
}

type openVPNSettingsForm struct {
	RemoteHost         string `json:"remote_host" form:"remote_host"`
	RemotePort         int    `json:"remote_port" form:"remote_port"`
	ServerPort         int    `json:"server_port" form:"server_port"`
	SubscriptionDomain string `json:"subscription_domain" form:"subscription_domain"`
}

func (a *OpenVPNController) saveSettings(c *gin.Context) {
	var form openVPNSettingsForm
	_ = c.ShouldBind(&form)
	if form.RemoteHost == "" {
		form.RemoteHost = c.PostForm("remote_host")
	}
	err := a.openvpnService.SaveSettings(form.RemoteHost, form.RemotePort, form.ServerPort)
	if err == nil {
		err = service.SetOpenVPNSubDomain(form.SubscriptionDomain)
	}
	jsonMsg(c, "OpenVPN settings saved successfully", err)
}

func (a *OpenVPNController) getSubDomain(c *gin.Context) {
	domain := service.GetOpenVPNSubDomain()
	jsonObj(c, gin.H{"domain": domain}, nil)
}

type openVPNInstallForm struct {
	Port  int    `json:"port" form:"port"`
	Proto string `json:"proto" form:"proto"`
}

func (a *OpenVPNController) install(c *gin.Context) {
	var form openVPNInstallForm
	_ = c.ShouldBind(&form)
	// The install is long-running (package installation + PKI build):
	// it is enqueued on the durable VPN sync queue and executed by the
	// background worker, so this request returns immediately and a
	// panel restart mid-install resumes it. The page polls the status
	// endpoint until the stack reports installed. This endpoint is the
	// ONLY way installation starts — client operations never install.
	err := service.EnqueueOpenVPNInstall(form.Port, form.Proto)
	jsonMsg(c, "OpenVPN installation started in the background", err)
}

func (a *OpenVPNController) log(c *gin.Context) {
	if ref := strings.TrimSpace(c.Query("inbound")); ref != "" {
		ib, err := service.NewVpnInboundService().ResolveInboundByRefScoped(model.VpnInboundKindOpenVPN, ref, a.inboundSurfaceScope(c, ""))
		if err != nil || ib == nil {
			jsonObj(c, gin.H{"log": ""}, fmt.Errorf("inbound %q not found", ref))
			return
		}
		logContent, err := a.openvpnService.GetLogForInbound(ib)
		jsonObj(c, gin.H{"log": logContent}, err)
		return
	}
	logContent, err := a.openvpnService.GetLog()
	jsonObj(c, gin.H{"log": logContent}, err)
}

// --- multi-inbound endpoints ----------------------------------------------

// inboundSurfaceScope resolves which OpenVPN surface a request to the
// module endpoints belongs to. These endpoints serve TWO surfaces after
// the OpenVPN split: the legacy module section (module page + token
// API), which sends no scope signal and owns the module scope, and the
// unified Inbounds page, which identifies itself with scope=inbound
// (query parameter or form field). Each surface only ever sees and
// mutates its own scope's inbounds.
func (a *OpenVPNController) inboundSurfaceScope(c *gin.Context, formScope string) string {
	if formScope == model.VpnScopeInbound || c.Query("scope") == model.VpnScopeInbound {
		return model.VpnScopeInbound
	}
	return model.VpnScopeModule
}

func (a *OpenVPNController) listInbounds(c *gin.Context) {
	scope := a.inboundSurfaceScope(c, "")
	if scope == model.VpnScopeModule {
		// The module surface bootstraps its own default inbound on
		// first use (never adopting the inbound scope's rows).
		_, _ = a.openvpnService.EnsureModuleDefaultInbound()
	}
	inbounds, err := service.NewVpnInboundService().ListInboundsScoped(model.VpnInboundKindOpenVPN, scope)
	jsonObj(c, inbounds, err)
}

type openVPNInboundForm struct {
	Id         int    `json:"id" form:"id"`
	Name       string `json:"name" form:"name"`
	Remark     string `json:"remark" form:"remark"`
	Port       int    `json:"port" form:"port"`
	Proto      string `json:"proto" form:"proto"`
	Subnet     string `json:"subnet" form:"subnet"`
	RemoteHost string `json:"remoteHost" form:"remoteHost"`
	RemotePort int    `json:"remotePort" form:"remotePort"`
	Settings   string `json:"settings" form:"settings"`
	Enable     *bool  `json:"enable" form:"enable"`
	// Scope is the calling surface's signal (see inboundSurfaceScope);
	// it is never taken from the stored row and cannot move a row
	// between scopes.
	Scope string `json:"scope" form:"scope"`
}

func (f *openVPNInboundForm) toModel() *model.VpnInbound {
	ib := &model.VpnInbound{
		Id: f.Id, Kind: model.VpnInboundKindOpenVPN, Name: f.Name,
		Remark: f.Remark, Port: f.Port, Proto: f.Proto, Subnet: f.Subnet,
		RemoteHost: f.RemoteHost, RemotePort: f.RemotePort,
		Settings: f.Settings, Enable: true,
	}
	if f.Enable != nil {
		ib.Enable = *f.Enable
	}
	return ib
}

func (a *OpenVPNController) addInbound(c *gin.Context) {
	var form openVPNInboundForm
	_ = c.ShouldBind(&form)
	scope := a.inboundSurfaceScope(c, form.Scope)
	if scope == model.VpnScopeModule {
		// The module default must exist first, so the new row is not
		// mistaken for the scope's first inbound (its default).
		_, _ = a.openvpnService.EnsureModuleDefaultInbound()
	}
	ib := form.toModel()
	ib.Scope = scope
	svc := service.NewVpnInboundService()
	if err := svc.CreateInbound(ib); err != nil {
		jsonMsg(c, "Failed to create inbound", err)
		return
	}
	// The registry row is committed; the daemon materialisation runs
	// asynchronously through the durable sync queue (a degraded
	// systemd used to hang this request for minutes and then report
	// failure for a create that had already landed).
	err := service.EnqueueVpnInboundSync(ib)
	jsonMsg(c, fmt.Sprintf("Inbound '%s' created successfully", ib.Name), err)
}

func (a *OpenVPNController) updateInbound(c *gin.Context) {
	var form openVPNInboundForm
	_ = c.ShouldBind(&form)
	scope := a.inboundSurfaceScope(c, form.Scope)
	svc := service.NewVpnInboundService()
	// The target row must belong to the caller's scope: one surface can
	// never edit the other surface's inbound by id.
	if _, err := svc.GetInboundScoped(form.Id, scope); err != nil {
		jsonMsg(c, "Failed to update inbound", err)
		return
	}
	if err := svc.UpdateInbound(form.toModel()); err != nil {
		jsonMsg(c, "Failed to update inbound", err)
		return
	}
	ib, err := svc.GetInbound(form.Id)
	if err == nil {
		err = service.EnqueueVpnInboundSync(ib)
	}
	jsonMsg(c, "Inbound updated successfully", err)
}

func (a *OpenVPNController) delInbound(c *gin.Context) {
	var form struct {
		Id    int    `json:"id" form:"id"`
		Scope string `json:"scope" form:"scope"`
	}
	_ = c.ShouldBind(&form)
	if form.Id <= 0 {
		if idStr := strings.TrimSpace(c.PostForm("id")); idStr != "" {
			form.Id, _ = strconv.Atoi(idStr)
		}
	}
	scope := a.inboundSurfaceScope(c, form.Scope)
	svc := service.NewVpnInboundService()
	ib, err := svc.GetInboundScoped(form.Id, scope)
	if err != nil {
		jsonMsg(c, "Failed to delete inbound", err)
		return
	}
	if err := svc.DeleteInbound(form.Id); err != nil {
		jsonMsg(c, "Failed to delete inbound", err)
		return
	}
	// Daemon teardown is queued durably (the row snapshot travels with
	// the task); the registry delete above is the committed state the
	// UI must reflect immediately.
	err = service.EnqueueVpnInboundRemove(ib, false)
	jsonMsg(c, fmt.Sprintf("Inbound '%s' deleted", ib.Name), err)
}

// --- unified row-menu actions (export / attach / reset / clone) ----------

func (a *OpenVPNController) inboundExportData(c *gin.Context) {
	scope := a.inboundSurfaceScope(c, c.Query("scope"))
	vpnInboundExportData(c, model.VpnInboundKindOpenVPN, scope, vpnInboundIdFromRequest(c, 0))
}

func (a *OpenVPNController) inboundAttachCandidates(c *gin.Context) {
	scope := a.inboundSurfaceScope(c, c.Query("scope"))
	vpnInboundAttachCandidates(c, model.VpnInboundKindOpenVPN, scope, vpnInboundIdFromRequest(c, 0))
}

func (a *OpenVPNController) inboundAttach(c *gin.Context) {
	var form vpnInboundAttachForm
	_ = c.ShouldBind(&form)
	scope := a.inboundSurfaceScope(c, form.Scope)
	vpnInboundAttach(c, model.VpnInboundKindOpenVPN, scope, form)
}

func (a *OpenVPNController) resetInboundTraffic(c *gin.Context) {
	var form vpnInboundIdForm
	_ = c.ShouldBind(&form)
	scope := a.inboundSurfaceScope(c, form.Scope)
	vpnInboundResetTraffic(c, model.VpnInboundKindOpenVPN, scope, vpnInboundIdFromRequest(c, form.Id))
}

func (a *OpenVPNController) cloneInbound(c *gin.Context) {
	var form vpnInboundCloneForm
	_ = c.ShouldBind(&form)
	scope := a.inboundSurfaceScope(c, form.Scope)
	clone, err := service.NewVpnInboundActionService().CloneInbound(
		model.VpnInboundKindOpenVPN, scope, form.Name, vpnInboundIdFromRequest(c, form.Id), form.Port)
	if err != nil {
		jsonMsg(c, "Failed to clone inbound", err)
		return
	}
	err = service.EnqueueVpnInboundSync(clone)
	jsonMsgObj(c, fmt.Sprintf("Inbound '%s' cloned successfully", clone.Name), clone, err)
}

// inboundConfig returns one inbound's server config file content
// (the default inbound resolves to the live legacy server.conf).
func (a *OpenVPNController) inboundConfig(c *gin.Context) {
	ref := strings.TrimSpace(c.Query("inbound"))
	ib, err := service.NewVpnInboundService().ResolveInboundByRefScoped(model.VpnInboundKindOpenVPN, ref, a.inboundSurfaceScope(c, ""))
	if err != nil || ib == nil {
		jsonObj(c, nil, fmt.Errorf("inbound %q not found", ref))
		return
	}
	confPath := service.OvpnInboundConfPath(ib)
	data, err := os.ReadFile(confPath)
	if err != nil && service.OvpnInboundUsesLegacyLayout(ib) {
		data, err = os.ReadFile("/etc/openvpn/server.conf")
	}
	if err != nil {
		jsonObj(c, gin.H{"inbound": ib, "config": ""}, err)
		return
	}
	jsonObj(c, gin.H{"inbound": ib, "config": string(data)}, nil)
}

func (a *OpenVPNController) replaceCert(c *gin.Context) {
	var form openVPNNameForm
	_ = c.ShouldBind(&form)
	name := strings.TrimSpace(form.Name)
	if name == "" {
		name = strings.TrimSpace(c.PostForm("name"))
	}
	if name == "" {
		name = strings.TrimSpace(c.Query("name"))
	}

	scope := a.openvpnScope(c, "update")
	if err := a.openvpnService.CanManageClient(scope, name); err != nil {
		pureJsonMsg(c, http.StatusForbidden, false, err.Error())
		return
	}

	profile, err := a.openvpnService.ReplaceOpenVPNCertificate(name)
	if err != nil {
		jsonMsg(c, "Failed to replace certificate", err)
		return
	}
	jsonObj(c, gin.H{"config": profile, "filename": fmt.Sprintf("%s.ovpn", name)}, nil)
}
