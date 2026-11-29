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
	g.POST("/restart", requireOwnerRole(), a.restart)
	g.GET("/log", requireOwnerRole(), a.log)
}

func (a *L2TPController) status(c *gin.Context) {
	scope := panelModuleScope(c, "l2tp", "read")
	status, err := a.l2tpService.GetStatus(scope)
	jsonObj(c, status, err)
}

type l2tpAddForm struct {
	Name         string `json:"name" form:"name"`
	Password     string `json:"password" form:"password"`
	TotalGB      int64  `json:"totalGB" form:"totalGB"`
	ExpiryTime   int64  `json:"expiryTime" form:"expiryTime"`
	LimitIP      int    `json:"limitIp" form:"limitIp"`
	OwnerAdminId int    `json:"ownerAdminId" form:"ownerAdminId"`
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
	jsonMsg(c, fmt.Sprintf("Client '%s' created successfully", name), err)
}

type l2tpUpdateForm struct {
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
