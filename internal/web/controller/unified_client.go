package controller

import (
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
	"github.com/mhsanaei/3x-ui/v3/internal/web/service"
	"github.com/mhsanaei/3x-ui/v3/internal/web/session"
)

// UnifiedClientController provisions one customer across the standalone
// VPN modules (OpenVPN, OpenConnect, L2TP/IPsec) in a single action, so
// the customer gets ONE combined subscription link instead of one
// account per module page. Owner role only: the action writes into every
// module at once, which is broader than any single module's create
// permission.
type UnifiedClientController struct {
	BaseController
	svc *service.UnifiedClientService
}

// NewUnifiedClientController creates the controller and mounts its routes
// under /panel/api/unified-clients.
func NewUnifiedClientController(g *gin.RouterGroup) *UnifiedClientController {
	a := &UnifiedClientController{svc: service.NewUnifiedClientService()}
	g.POST("/add", requireOwnerRole(), a.add)
	g.GET("/inbounds", requireOwnerRole(), a.inbounds)
	return a
}

func (a *UnifiedClientController) loginUser(c *gin.Context) *model.User {
	var user *model.User
	func() {
		defer func() {
			if recover() != nil {
				user = nil
			}
		}()
		user = session.GetLoginUser(c)
	}()
	return user
}

type unifiedClientAddForm struct {
	Name       string `json:"name" form:"name"`
	Password   string `json:"password" form:"password"`
	TotalGB    int64  `json:"totalGB" form:"totalGB"`
	ExpiryTime int64  `json:"expiryTime" form:"expiryTime"`
	LimitIP    int    `json:"limitIp" form:"limitIp"`
	SubId      string `json:"subId" form:"subId"`

	OpenVPNInboundIds     []int `json:"openvpnInboundIds" form:"openvpnInboundIds"`
	OpenConnectInboundIds []int `json:"openconnectInboundIds" form:"openconnectInboundIds"`
	IKEv2InboundIds       []int `json:"ikev2InboundIds" form:"ikev2InboundIds"`
	L2TP                  bool  `json:"l2tp" form:"l2tp"`
}

func (a *UnifiedClientController) add(c *gin.Context) {
	var form unifiedClientAddForm
	_ = c.ShouldBind(&form)

	ownerAdminId := 0
	if user := a.loginUser(c); user != nil {
		ownerAdminId = user.Id
	}

	result, err := a.svc.CreateUnifiedClient(service.UnifiedClientRequest{
		Name:                  strings.TrimSpace(form.Name),
		Password:              form.Password,
		TotalGB:               form.TotalGB,
		ExpiryTime:            form.ExpiryTime,
		LimitIP:               form.LimitIP,
		SubId:                 strings.TrimSpace(form.SubId),
		OpenVPNInboundIds:     form.OpenVPNInboundIds,
		OpenConnectInboundIds: form.OpenConnectInboundIds,
		IKEv2InboundIds:       form.IKEv2InboundIds,
		L2TP:                  form.L2TP,
	}, ownerAdminId)
	if err != nil {
		jsonObj(c, nil, err)
		return
	}
	jsonObj(c, result, nil)
}

// unifiedInboundGroups is the registry snapshot the creation form renders:
// every kind's inbounds, with the defaults flagged.
type unifiedInboundGroups struct {
	OpenVPN     []model.VpnInbound `json:"openvpn"`
	OpenConnect []model.VpnInbound `json:"openconnect"`
	IKEv2       []model.VpnInbound `json:"ikev2"`
	L2TP        []model.VpnInbound `json:"l2tp"`
}

func (a *UnifiedClientController) inbounds(c *gin.Context) {
	svc := service.NewVpnInboundService()
	groups := unifiedInboundGroups{
		OpenVPN:     []model.VpnInbound{},
		OpenConnect: []model.VpnInbound{},
		IKEv2:       []model.VpnInbound{},
		L2TP:        []model.VpnInbound{},
	}
	var err error
	if groups.OpenVPN, err = svc.ListInboundsScoped(model.VpnInboundKindOpenVPN, model.VpnScopeInbound); err != nil {
		jsonObj(c, nil, err)
		return
	}
	if groups.OpenConnect, err = svc.ListInbounds(model.VpnInboundKindOpenConnect); err != nil {
		jsonObj(c, nil, err)
		return
	}
	if groups.IKEv2, err = svc.ListInbounds(model.VpnInboundKindIKEv2); err != nil {
		jsonObj(c, nil, err)
		return
	}
	if groups.L2TP, err = svc.ListInbounds(model.VpnInboundKindL2TP); err != nil {
		jsonObj(c, nil, err)
		return
	}
	jsonObj(c, groups, nil)
}
