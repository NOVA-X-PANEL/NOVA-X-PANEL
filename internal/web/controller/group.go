package controller

import (
	"bufio"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"

	"github.com/mhsanaei/3x-ui/v3/internal/logger"
	"github.com/mhsanaei/3x-ui/v3/internal/util/common"
	"github.com/mhsanaei/3x-ui/v3/internal/web/service"

	"github.com/gin-gonic/gin"
)

type GroupController struct {
	clientService  service.ClientService
	xrayService    service.XrayService
	settingService service.SettingService
}

func (a *GroupController) groupAllowed(c *gin.Context, group string) bool {
	_, role, ok := loginActiveAdminRole(c)
	if !ok || role == nil || role.OwnerRole {
		return true
	}
	restrict, allowAll, allowed := service.RoleGroupAccessScope(role)
	if !restrict || allowAll {
		return true
	}
	g := strings.TrimSpace(group)
	for _, it := range allowed {
		if strings.EqualFold(it, g) {
			return true
		}
	}
	return false
}

func NewGroupController(g *gin.RouterGroup) *GroupController {
	a := &GroupController{}
	a.initRouter(g)
	return a
}

func (a *GroupController) initRouter(g *gin.RouterGroup) {
	groupsRead := requireAnyPanelPermission(
		panelPermissionRequirement{Section: "groups", Permission: "view"},
		panelPermissionRequirement{Section: "groups", Permission: "viewSimple"},
	)
	g.GET("/groups", groupsRead, a.list)
	g.GET("/groups/:name/emails", groupsRead, a.emails)
	g.POST("/groups/create", requirePanelPermission("groups", "create"), a.create)
	g.POST("/groups/rename", requirePanelPermission("groups", "update"), a.rename)
	g.POST("/groups/delete", requirePanelPermission("groups", "delete"), a.delete)
	g.POST("/groups/resetTraffic", requirePanelPermission("clients", "resetUsage"), a.resetTraffic)
	g.POST("/groups/bulkAdd", requirePanelPermission("groups", "update"), a.bulkAdd)
	g.POST("/groups/bulkRemove", requirePanelPermission("groups", "update"), a.bulkRemove)
	g.GET("/groups/clientPage", requirePanelPermission("settings", "update"), a.clientPage)
	g.GET("/groups/subLinks/export", requirePanelPermission("settings", "update"), a.exportSubLinks)
	g.POST("/groups/:name/hosts", requirePanelPermission("settings", "update"), a.setHosts)
}

func (a *GroupController) list(c *gin.Context) {
	rows, err := a.clientService.ListGroups()
	if err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	_, role, ok := loginActiveAdminRole(c)
	if ok && role != nil && !role.OwnerRole {
		restrict, allowAll, allowed := service.RoleGroupAccessScope(role)
		if restrict && !allowAll {
			allowedMap := make(map[string]bool, len(allowed))
			for _, it := range allowed {
				allowedMap[strings.ToLower(strings.TrimSpace(it))] = true
			}
			filtered := rows[:0]
			for _, r := range rows {
				if allowedMap[strings.ToLower(strings.TrimSpace(r.Name))] {
					filtered = append(filtered, r)
				}
			}
			rows = filtered
		}
	}
	jsonObj(c, rows, nil)
}

func (a *GroupController) emails(c *gin.Context) {
	name := c.Param("name")
	if !a.groupAllowed(c, name) {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), common.NewError("access denied for group"))
		return
	}
	emails, err := a.clientService.EmailsByGroup(name)
	if err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	jsonObj(c, emails, nil)
}

type groupCreateBody struct {
	Name         string   `json:"name"`
	HostGroupIds []string `json:"hostGroupIds"`
}

func (a *GroupController) create(c *gin.Context) {
	var body groupCreateBody
	if err := c.ShouldBindJSON(&body); err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	if err := a.clientService.CreateGroup(body.Name, body.HostGroupIds); err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	jsonObj(c, gin.H{"name": body.Name}, nil)
	notifyClientsChanged()
}

type groupRenameBody struct {
	OldName      string    `json:"oldName"`
	NewName      string    `json:"newName"`
	HostGroupIds *[]string `json:"hostGroupIds"`
}

func (a *GroupController) rename(c *gin.Context) {
	var body groupRenameBody
	if err := c.ShouldBindJSON(&body); err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	if !a.groupAllowed(c, body.OldName) || !a.groupAllowed(c, body.NewName) {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), common.NewError("access denied for group"))
		return
	}
	affected, err := a.clientService.RenameGroup(body.OldName, body.NewName)
	if err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	if strings.TrimSpace(body.OldName) != strings.TrimSpace(body.NewName) {
		a.xrayService.SetToNeedRestart()
	}
	jsonObj(c, gin.H{"affected": affected}, nil)
	notifyClientsChanged()
}

type groupDeleteBody struct {
	Name string `json:"name"`
}

func (a *GroupController) delete(c *gin.Context) {
	var body groupDeleteBody
	if err := c.ShouldBindJSON(&body); err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	if !a.groupAllowed(c, body.Name) {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), common.NewError("access denied for group"))
		return
	}
	affected, err := a.clientService.DeleteGroup(body.Name)
	if err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	a.xrayService.SetToNeedRestart()
	jsonObj(c, gin.H{"affected": affected}, nil)
	notifyClientsChanged()
}

type groupResetTrafficBody struct {
	Name string `json:"name"`
}

type groupHostsBody struct {
	HostGroupIds []string `json:"hostGroupIds"`
}

func (a *GroupController) setHosts(c *gin.Context) {
	var body groupHostsBody
	if err := c.ShouldBindJSON(&body); err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	ids, err := a.clientService.SetGroupHostGroups(c.Param("name"), body.HostGroupIds)
	if err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	jsonObj(c, gin.H{"hostGroupIds": ids}, nil)
	notifyClientsChanged()
}

func (a *GroupController) resetTraffic(c *gin.Context) {
	var body groupResetTrafficBody
	if err := c.ShouldBindJSON(&body); err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	if !a.groupAllowed(c, body.Name) {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), common.NewError("access denied for group"))
		return
	}
	if err := a.clientService.ResetGroupTraffic(body.Name); err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	jsonObj(c, gin.H{"name": body.Name}, nil)
	notifyClientsChanged()
}

type bulkAddToGroupRequest struct {
	Emails    []string                      `json:"emails"`
	Group     string                        `json:"group"`
	InboundID *int                          `json:"inboundId"`
	Selection *service.GroupClientSelection `json:"selection"`
}

func (a *GroupController) bulkAdd(c *gin.Context) {
	var req bulkAddToGroupRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	if strings.TrimSpace(req.Group) == "" {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), common.NewError("group name is required"))
		return
	}
	if !a.groupAllowed(c, req.Group) {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), common.NewError("access denied for group"))
		return
	}
	affected, err := a.clientService.AddToGroup(req.Emails, req.Group)
	if err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	jsonObj(c, gin.H{"affected": affected}, nil)
	notifyClientsChanged()
}

type bulkRemoveFromGroupRequest struct {
	Emails    []string                      `json:"emails"`
	Group     string                        `json:"group"`
	Selection *service.GroupClientSelection `json:"selection"`
}

func (a *GroupController) bulkRemove(c *gin.Context) {
	var req bulkRemoveFromGroupRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	if (req.Selection != nil && len(req.Emails) != 0) || (req.Selection == nil && req.Group != "") {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), common.NewError("use one client scope"))
		return
	}
	var affected int
	var err error
	if req.Selection != nil {
		affected, err = a.clientService.ChangeGroupSelection(c.Request.Context(), req.Group, "remove", *req.Selection)
	} else {
		affected, err = a.clientService.RemoveFromGroup(req.Emails)
	}
	if err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	jsonObj(c, gin.H{"affected": affected}, nil)
	if affected > 0 {
		a.xrayService.SetToNeedRestart()
		notifyClientsChanged()
	}
}

func (a *GroupController) clientPage(c *gin.Context) {
	var params service.GroupClientPageParams
	if err := c.ShouldBindQuery(&params); err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	page, err := a.clientService.ListGroupClients(c.Request.Context(), params)
	jsonObj(c, page, err)
}

func (a *GroupController) exportSubLinks(c *gin.Context) {
	links, err := a.settingService.GetPanelSubscriptionLinks(c.Request.Host)
	if err != nil {
		c.String(http.StatusInternalServerError, "%s", I18nWeb(c, "somethingWentWrong"))
		return
	}
	group := strings.TrimSpace(c.Query("group"))
	if !links.Enable || links.URI == "" || group == "" {
		c.String(http.StatusBadRequest, "group and enabled subscriptions are required")
		return
	}

	serveGroupSubscriptionExport(c, links, func(visit func(email, subID string) error) error {
		return a.clientService.WalkGroupSubscriptionClients(c.Request.Context(), group, visit)
	})
}

func serveGroupSubscriptionExport(c *gin.Context, links service.PanelSubscriptionLinks, walk func(func(email, subID string) error) error) {
	file, err := os.CreateTemp("", "x-ui-group-links-*.txt")
	if err != nil {
		groupSubscriptionExportFailed(c, err)
		return
	}
	defer func() {
		_ = file.Close()
		_ = os.Remove(file.Name())
	}()

	// Stage the output so a mid-query failure cannot publish a partial download.
	if err := writeGroupSubscriptionExport(file, links, walk); err != nil {
		groupSubscriptionExportFailed(c, err)
		return
	}
	size, err := file.Seek(0, io.SeekCurrent)
	if err == nil {
		_, err = file.Seek(0, io.SeekStart)
	}
	if err != nil {
		groupSubscriptionExportFailed(c, err)
		return
	}
	c.DataFromReader(http.StatusOK, size, "text/plain; charset=utf-8", file, map[string]string{
		"Content-Disposition": `attachment; filename="sub-links.txt"`,
		"Cache-Control":       "no-store",
	})
}

func writeGroupSubscriptionExport(dst io.Writer, links service.PanelSubscriptionLinks, walk func(func(email, subID string) error) error) error {
	out := bufio.NewWriter(dst)
	first := true
	err := walk(func(email, subID string) error {
		if !first {
			if err := out.WriteByte('\n'); err != nil {
				return err
			}
		}
		first = false
		if _, err := fmt.Fprintf(out, "%s\t%s%s", email, links.URI, subID); err != nil {
			return err
		}
		if links.JSONEnable && links.JSONURI != "" {
			_, err := fmt.Fprintf(out, "\t%s%s", links.JSONURI, subID)
			return err
		}
		return nil
	})
	if err != nil {
		return err
	}
	return out.Flush()
}

func groupSubscriptionExportFailed(c *gin.Context, err error) {
	if c.Request.Context().Err() == nil {
		logger.Warning("group subscription export failed:", err)
		c.String(http.StatusInternalServerError, "%s", I18nWeb(c, "somethingWentWrong"))
	}
}
