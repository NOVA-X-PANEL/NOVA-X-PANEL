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

	err := a.openconnectService.AddClient(name, password, form.TotalGB, form.ExpiryTime, form.LimitIP, ownerAdminId)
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

	err := a.openconnectService.UpdateClient(name, password, totalGB, expiryTime, limitIP, enable)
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
