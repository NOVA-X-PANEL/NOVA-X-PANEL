package controller

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/mhsanaei/3x-ui/v3/internal/database"
	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
	"github.com/mhsanaei/3x-ui/v3/internal/web/service"
)

// OpenConnectController provides HTTP endpoints for managing the ocserv
// (Cisco AnyConnect) server, mirroring OpenVPNController's routes and
// permission conventions under the "openconnect" RBAC section.
type OpenConnectController struct {
	BaseController
	openconnectService service.OpenConnectService
}

// NewOpenConnectController creates an OpenConnectController and mounts its routes.
func NewOpenConnectController(g *gin.RouterGroup) *OpenConnectController {
	a := &OpenConnectController{}
	a.initRouter(g)
	return a
}

func (a *OpenConnectController) initRouter(g *gin.RouterGroup) {
	g.GET("/status", requireAnyPanelPermission(
		panelPermissionRequirement{"openconnect", "read"},
		panelPermissionRequirement{"openconnect", "view"},
		panelPermissionRequirement{"openconnect", "read_simple"},
	), a.status)
	g.GET("/inbounds", requireAnyPanelPermission(
		panelPermissionRequirement{"openconnect", "read"},
		panelPermissionRequirement{"openconnect", "view"},
		panelPermissionRequirement{"openconnect", "read_simple"},
	), a.listInbounds)
	g.POST("/inbounds/add", requireOwnerRole(), a.addInbound)
	g.POST("/inbounds/update", requireOwnerRole(), a.updateInbound)
	g.POST("/inbounds/del", requireOwnerRole(), a.delInbound)
	g.GET("/inbounds/exportData", requireOwnerRole(), a.inboundExportData)
	g.GET("/inbounds/attachCandidates", requireOwnerRole(), a.inboundAttachCandidates)
	g.POST("/inbounds/attach", requireOwnerRole(), a.inboundAttach)
	g.POST("/inbounds/resetTraffic", requireOwnerRole(), a.resetInboundTraffic)
	g.POST("/inbounds/clone", requireOwnerRole(), a.cloneInbound)
	g.POST("/settings", requireOwnerRole(), a.saveSettings)
	g.POST("/install", requireOwnerRole(), a.install)
	g.POST("/client/add", requirePanelPermission("openconnect", "create"), a.addClient)
	g.POST("/client/update", requireAnyPanelPermission(panelPermissionRequirement{"openconnect", "update"}), a.updateClient)
	g.POST("/client/reset", requireAnyPanelPermission(panelPermissionRequirement{"openconnect", "reset_usage"}, panelPermissionRequirement{"openconnect", "resetUsage"}), a.resetTraffic)
	g.POST("/client/del", requireAnyPanelPermission(panelPermissionRequirement{"openconnect", "delete"}), a.delClient)
	g.POST("/client/kill", requireAnyPanelPermission(panelPermissionRequirement{"openconnect", "kill"}), a.killClient)
	g.POST("/restart", requireOwnerRole(), a.restart)
	g.GET("/log", requireOwnerRole(), a.log)
}

func (a *OpenConnectController) status(c *gin.Context) {
	scope := panelModuleScope(c, "openconnect", "read")
	if ref := strings.TrimSpace(c.Query("inbound")); ref != "" {
		status, err := a.openconnectService.GetStatusForInbound(ref, scope)
		jsonObj(c, status, err)
		return
	}
	status, err := a.openconnectService.GetStatus(scope)
	jsonObj(c, status, err)
}

type openConnectAddForm struct {
	Name         string `json:"name" form:"name"`
	Password     string `json:"password" form:"password"`
	TotalGB      int64  `json:"totalGB" form:"totalGB"`
	ExpiryTime   int64  `json:"expiryTime" form:"expiryTime"`
	LimitIP      int    `json:"limitIp" form:"limitIp"`
	OwnerAdminId int    `json:"ownerAdminId" form:"ownerAdminId"`
	InboundIds   string `json:"inboundIds" form:"inboundIds"`
	SpeedLimit   int    `json:"speedLimit" form:"speedLimit"`
}

func (a *OpenConnectController) addClient(c *gin.Context) {
	var form openConnectAddForm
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

	scope := panelModuleScope(c, "openconnect", "create")
	ownerAdminId := scope.AdminID
	if scope.IsOwner && form.OwnerAdminId > 0 {
		ownerAdminId = form.OwnerAdminId
	}

	inboundIds := strings.TrimSpace(form.InboundIds)
	if inboundIds == "" {
		inboundIds = strings.TrimSpace(c.PostForm("inboundIds"))
	}
	err := a.openconnectService.AddClientWithInbounds(name, password, form.TotalGB, form.ExpiryTime, form.LimitIP, inboundIds, form.SpeedLimit, ownerAdminId)
	jsonMsg(c, fmt.Sprintf("Client '%s' created successfully", name), err)
}

type openConnectUpdateForm struct {
	Name          string `json:"name" form:"name"`
	Password      string `json:"password" form:"password"`
	TotalGB       int64  `json:"totalGB" form:"totalGB"`
	TotalGBAlt    int64  `json:"total_gb" form:"total_gb"`
	ExpiryTime    int64  `json:"expiryTime" form:"expiryTime"`
	ExpiryTimeAlt int64  `json:"expiry_time" form:"expiry_time"`
	LimitIP       int    `json:"limitIp" form:"limitIp"`
	LimitIPAlt    int    `json:"limit_ip" form:"limit_ip"`
	Enable        *bool  `json:"enable" form:"enable"`
	InboundIds    string `json:"inboundIds" form:"inboundIds"`
	SpeedLimit    int    `json:"speedLimit" form:"speedLimit"`
	SpeedLimitAlt int    `json:"speed_limit" form:"speed_limit"`
}

func (a *OpenConnectController) updateClient(c *gin.Context) {
	var form openConnectUpdateForm
	_ = c.ShouldBind(&form)

	name := strings.TrimSpace(form.Name)
	if name == "" {
		name = strings.TrimSpace(c.PostForm("name"))
	}

	scope := panelModuleScope(c, "openconnect", "update")
	if err := a.openconnectService.CanManageClient(scope, name); err != nil {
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
	var existingUser model.OpenConnectUser
	if db != nil && name != "" {
		_ = db.Where("name = ?", name).First(&existingUser)
	}
	enable := existingUser.Enable
	if form.Enable != nil {
		enable = *form.Enable
	} else if enableStr := c.PostForm("enable"); enableStr != "" {
		enable = enableStr == "true" || enableStr == "1"
	}

	inboundIds := strings.TrimSpace(form.InboundIds)
	if inboundIds == "" {
		inboundIds = strings.TrimSpace(c.PostForm("inboundIds"))
	}
	speedLimit := form.SpeedLimit
	if speedLimit == 0 && form.SpeedLimitAlt != 0 {
		speedLimit = form.SpeedLimitAlt
	}
	err := a.openconnectService.UpdateClientWithInbounds(name, password, totalGB, expiryTime, limitIP, enable, inboundIds, speedLimit)
	jsonMsg(c, fmt.Sprintf("Client '%s' updated successfully", name), err)
}

type moduleNameForm struct {
	Name string `json:"name" form:"name"`
}

func moduleFormName(c *gin.Context, form *moduleNameForm) string {
	name := strings.TrimSpace(form.Name)
	if name == "" {
		name = strings.TrimSpace(c.PostForm("name"))
	}
	if name == "" {
		name = strings.TrimSpace(c.Query("name"))
	}
	return name
}

func (a *OpenConnectController) resetTraffic(c *gin.Context) {
	var form moduleNameForm
	_ = c.ShouldBind(&form)
	name := moduleFormName(c, &form)

	scope := panelModuleScope(c, "openconnect", "reset_usage")
	if err := a.openconnectService.CanManageClient(scope, name); err != nil {
		pureJsonMsg(c, http.StatusForbidden, false, err.Error())
		return
	}
	err := a.openconnectService.ResetClientTraffic(name)
	jsonMsg(c, fmt.Sprintf("Traffic for '%s' reset successfully", name), err)
}

func (a *OpenConnectController) delClient(c *gin.Context) {
	var form moduleNameForm
	_ = c.ShouldBind(&form)
	name := moduleFormName(c, &form)

	scope := panelModuleScope(c, "openconnect", "delete")
	if err := a.openconnectService.CanManageClient(scope, name); err != nil {
		pureJsonMsg(c, http.StatusForbidden, false, err.Error())
		return
	}
	err := a.openconnectService.DeleteClient(name)
	jsonMsg(c, fmt.Sprintf("Client '%s' deleted", name), err)
}

func (a *OpenConnectController) killClient(c *gin.Context) {
	var form moduleNameForm
	_ = c.ShouldBind(&form)
	name := moduleFormName(c, &form)

	scope := panelModuleScope(c, "openconnect", "kill")
	if err := a.openconnectService.CanManageClient(scope, name); err != nil {
		pureJsonMsg(c, http.StatusForbidden, false, err.Error())
		return
	}
	err := a.openconnectService.KillClient(name)
	jsonMsg(c, fmt.Sprintf("Client '%s' disconnected", name), err)
}

func (a *OpenConnectController) restart(c *gin.Context) {
	err := a.openconnectService.RestartService()
	jsonMsg(c, "OpenConnect service restarted successfully", err)
}

type openConnectSettingsForm struct {
	RemoteHost       string `json:"remote_host" form:"remote_host"`
	RemotePort       int    `json:"remote_port" form:"remote_port"`
	TCPPort          int    `json:"tcp_port" form:"tcp_port"`
	UDPPort          int    `json:"udp_port" form:"udp_port"`
	Subnet           string `json:"subnet" form:"subnet"`
	CamouflageSecret string `json:"camouflage_secret" form:"camouflage_secret"`
}

func (a *OpenConnectController) saveSettings(c *gin.Context) {
	var form openConnectSettingsForm
	_ = c.ShouldBind(&form)
	if form.RemoteHost == "" {
		form.RemoteHost = c.PostForm("remote_host")
	}
	err := a.openconnectService.SaveSettings(form.RemoteHost, form.RemotePort, form.TCPPort, form.UDPPort, form.Subnet, form.CamouflageSecret)
	jsonMsg(c, "OpenConnect settings saved successfully", err)
}

type openConnectInstallForm struct {
	Port int `json:"port" form:"port"`
}

func (a *OpenConnectController) install(c *gin.Context) {
	var form openConnectInstallForm
	_ = c.ShouldBind(&form)
	err := a.openconnectService.AutoInstallOpenConnect(form.Port)
	jsonMsg(c, "OpenConnect installed and initialized successfully", err)
}

func (a *OpenConnectController) log(c *gin.Context) {
	logContent, err := a.openconnectService.GetLog()
	jsonObj(c, gin.H{"log": logContent}, err)
}

// --- multi-inbound management -------------------------------------------------

func (a *OpenConnectController) listInbounds(c *gin.Context) {
	inbounds, err := service.NewVpnInboundService().ListInbounds(model.VpnInboundKindOpenConnect)
	if inbounds == nil {
		inbounds = []model.VpnInbound{}
	}
	jsonObj(c, inbounds, err)
}

type openConnectInboundForm struct {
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
}

func (a *OpenConnectController) addInbound(c *gin.Context) {
	var form openConnectInboundForm
	_ = c.ShouldBind(&form)
	ib := &model.VpnInbound{
		Kind:       model.VpnInboundKindOpenConnect,
		Name:       strings.TrimSpace(form.Name),
		Remark:     form.Remark,
		Port:       form.Port,
		Proto:      form.Proto,
		Subnet:     strings.TrimSpace(form.Subnet),
		RemoteHost: strings.TrimSpace(form.RemoteHost),
		RemotePort: form.RemotePort,
		Settings:   form.Settings,
		Enable:     true,
	}
	if form.Enable != nil {
		ib.Enable = *form.Enable
	}
	svc := service.NewVpnInboundService()
	if err := svc.CreateInbound(ib); err != nil {
		jsonMsg(c, "Failed to create OpenConnect inbound", err)
		return
	}
	err := a.openconnectService.SyncOpenConnectInbound(ib)
	jsonMsg(c, fmt.Sprintf("OpenConnect inbound '%s' created successfully", ib.Name), err)
}

func (a *OpenConnectController) updateInbound(c *gin.Context) {
	var form openConnectInboundForm
	_ = c.ShouldBind(&form)
	svc := service.NewVpnInboundService()
	existing, err := svc.GetInbound(form.Id)
	if err != nil {
		jsonMsg(c, "OpenConnect inbound not found", err)
		return
	}
	existing.Remark = form.Remark
	existing.Port = form.Port
	existing.Proto = form.Proto
	existing.Subnet = strings.TrimSpace(form.Subnet)
	existing.RemoteHost = strings.TrimSpace(form.RemoteHost)
	existing.RemotePort = form.RemotePort
	existing.Settings = form.Settings
	if form.Enable != nil {
		existing.Enable = *form.Enable
	}
	if err := svc.UpdateInbound(existing); err != nil {
		jsonMsg(c, "Failed to update OpenConnect inbound", err)
		return
	}
	updated, err := svc.GetInbound(form.Id)
	if err != nil {
		jsonMsg(c, "OpenConnect inbound not found", err)
		return
	}
	err = a.openconnectService.SyncOpenConnectInbound(updated)
	jsonMsg(c, fmt.Sprintf("OpenConnect inbound '%s' updated successfully", updated.Name), err)
}

type openConnectInboundDelForm struct {
	Id int `json:"id" form:"id"`
}

func (a *OpenConnectController) delInbound(c *gin.Context) {
	var form openConnectInboundDelForm
	_ = c.ShouldBind(&form)
	svc := service.NewVpnInboundService()
	ib, err := svc.GetInbound(form.Id)
	if err != nil {
		jsonMsg(c, "OpenConnect inbound not found", err)
		return
	}
	wasDefault := ib.IsDefault
	// Registry first: DeleteInbound promotes the oldest successor when
	// the row was the kind's default, and deletes a sole default too —
	// either way the runtime handling below runs against the final
	// registry state. (Previously the teardown ran first, so a refused
	// registry delete could still leave a torn-down runtime behind.)
	if err := svc.DeleteInbound(form.Id); err != nil {
		jsonMsg(c, "Failed to delete OpenConnect inbound", err)
		return
	}
	if wasDefault {
		// The default's runtime is a ROLE — the shared main ocserv
		// layout — which the promoted successor has just assumed.
		// Tearing anything down here would kill the successor's
		// daemon; re-sync the successor into the main layout instead.
		// With NO successor the kind is gone entirely: stop the shared
		// daemon so the deleted inbound's profile stops being served.
		successor, err := svc.DefaultInbound(model.VpnInboundKindOpenConnect)
		if err == nil && successor != nil {
			err = a.openconnectService.SyncOpenConnectInbound(successor)
		} else if err == nil {
			err = a.openconnectService.TeardownOpenConnectDefault()
		}
		jsonMsg(c, fmt.Sprintf("OpenConnect inbound '%s' deleted", ib.Name), err)
		return
	}
	err = a.openconnectService.RemoveOpenConnectInbound(ib)
	jsonMsg(c, fmt.Sprintf("OpenConnect inbound '%s' deleted", ib.Name), err)
}

// --- unified row-menu actions (export / attach / reset / clone) ----------

func (a *OpenConnectController) inboundExportData(c *gin.Context) {
	vpnInboundExportData(c, model.VpnInboundKindOpenConnect, "", vpnInboundIdFromRequest(c, 0))
}

func (a *OpenConnectController) inboundAttachCandidates(c *gin.Context) {
	vpnInboundAttachCandidates(c, model.VpnInboundKindOpenConnect, "", vpnInboundIdFromRequest(c, 0))
}

func (a *OpenConnectController) inboundAttach(c *gin.Context) {
	var form vpnInboundAttachForm
	_ = c.ShouldBind(&form)
	vpnInboundAttach(c, model.VpnInboundKindOpenConnect, "", form)
}

func (a *OpenConnectController) resetInboundTraffic(c *gin.Context) {
	var form vpnInboundIdForm
	_ = c.ShouldBind(&form)
	vpnInboundResetTraffic(c, model.VpnInboundKindOpenConnect, "", vpnInboundIdFromRequest(c, form.Id))
}

func (a *OpenConnectController) cloneInbound(c *gin.Context) {
	var form vpnInboundCloneForm
	_ = c.ShouldBind(&form)
	clone, err := service.NewVpnInboundActionService().CloneInbound(
		model.VpnInboundKindOpenConnect, "", form.Name, vpnInboundIdFromRequest(c, form.Id), form.Port)
	if err != nil {
		jsonMsg(c, "Failed to clone inbound", err)
		return
	}
	err = a.openconnectService.SyncOpenConnectInbound(clone)
	jsonMsgObj(c, fmt.Sprintf("OpenConnect inbound '%s' cloned successfully", clone.Name), clone, err)
}
