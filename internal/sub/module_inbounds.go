package sub

import (
	"fmt"
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/skip2/go-qrcode"

	"github.com/mhsanaei/3x-ui/v3/internal/database"
	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
	"github.com/mhsanaei/3x-ui/v3/internal/web/service"
)

// Multi-inbound subscription delivery: per-inbound OpenVPN profiles, the
// all-in-one OpenVPN profile, the OpenConnect connect-URL QR, and the IKEv2
// delivery artifacts. The legacy endpoints (/{subid}/l2tp.mobileconfig,
// /{subid}/info) are untouched and keep serving the DEFAULT inbound exactly
// as before; /{subid}/openvpn.ovpn serves the combined profile built from
// the identity's entitled inbounds (see OpenVPNService.BuildCombinedProfile).

// resolveOpenVPNUserForSub mirrors subOpenVPN's identity chain (sub_id,
// then name/email, then Xray client emails, then the client record).
func (a *SUBController) resolveOpenVPNUserForSub(c *gin.Context, subId string) *model.OpenVPNUser {
	var ovpnUser model.OpenVPNUser
	db := database.GetDB()
	if err := db.Where("sub_id = ?", subId).First(&ovpnUser).Error; err != nil || ovpnUser.Id == 0 {
		if err := db.Where("name = ? OR email = ?", subId, subId).First(&ovpnUser).Error; err != nil || ovpnUser.Id == 0 {
			_, host, _, _ := a.subService.ResolveRequest(c)
			subReq := a.subService.ForRequest(host)
			inbounds, _ := subReq.getInboundsBySubId(subId)
			var clientEmails []string
			for _, ib := range inbounds {
				for _, cl := range subReq.matchingClients(ib, subId) {
					if cl.Email != "" {
						clientEmails = append(clientEmails, cl.Email)
					}
				}
			}
			if len(clientEmails) > 0 {
				_ = db.Where("name IN ? OR email IN ?", clientEmails, clientEmails).First(&ovpnUser).Error
			}
			if ovpnUser.Id == 0 {
				var clientRec model.ClientRecord
				if db.Where("sub_id = ?", subId).First(&clientRec).Error == nil && clientRec.Email != "" {
					_ = db.Where("name = ? OR email = ?", clientRec.Email, clientRec.Email).First(&ovpnUser).Error
				}
			}
		}
	}
	if ovpnUser.Id == 0 {
		return nil
	}
	return &ovpnUser
}

// resolveModuleIdentityForSub is resolveModuleIdentity plus the Xray-email
// / client-record fallback chain subL2TPMobileConfig has always used.
func (a *SUBController) resolveModuleIdentityForSub(c *gin.Context, subId string) moduleIdentity {
	identity := resolveModuleIdentity(subId, nil)
	if identity.any() {
		return identity
	}
	_, host, _, _ := a.subService.ResolveRequest(c)
	subReq := a.subService.ForRequest(host)
	inbounds, _ := subReq.getInboundsBySubId(subId)
	var clientEmails []string
	for _, ib := range inbounds {
		for _, cl := range subReq.matchingClients(ib, subId) {
			if cl.Email != "" {
				clientEmails = append(clientEmails, cl.Email)
			}
		}
	}
	if len(clientEmails) == 0 {
		var clientRec model.ClientRecord
		if database.GetDB().Where("sub_id = ?", subId).First(&clientRec).Error == nil && clientRec.Email != "" {
			clientEmails = append(clientEmails, clientRec.Email)
		}
	}
	if len(clientEmails) > 0 {
		identity = resolveModuleIdentity(subId, clientEmails)
	}
	return identity
}

// entitledInbound resolves an inbound reference within a kind and checks
// the user's entitlement to it. ok=false means "answer 404" (unknown ref
// and not-entitled are indistinguishable to the caller, by design).
func entitledInbound(storedIds, kind, ref string) (*model.VpnInbound, bool) {
	return entitledInboundScoped(storedIds, kind, ref, "")
}

// entitledInboundScoped is entitledInbound resolved within one OpenVPN
// surface scope: an OpenVPN profile download only ever resolves
// inbounds of the downloading user's own scope.
func entitledInboundScoped(storedIds, kind, ref string, scope string) (*model.VpnInbound, bool) {
	svc := service.NewVpnInboundService()
	ib, err := svc.ResolveInboundByRefScoped(kind, ref, scope)
	if err != nil || ib == nil {
		return nil, false
	}
	all, err := svc.ListInboundsScoped("", scope)
	if err != nil {
		return nil, false
	}
	if !service.UserEntitledTo(storedIds, ib, all) {
		return nil, false
	}
	return ib, true
}

// subOpenVPNProfile serves the .ovpn for ONE entitled OpenVPN inbound
// (/{subid}/ovpn/<inbound-name>). Unlike the legacy download, per-inbound
// profiles are self-contained (Ovira-style): for cert+password and
// user+password inbounds the credentials ride inside the profile.
func (a *SUBController) subOpenVPNProfile(c *gin.Context) {
	subId := c.Param("subid")
	user := a.resolveOpenVPNUserForSub(c, subId)
	if user == nil {
		c.String(http.StatusNotFound, "OpenVPN profile not found for this subscription")
		return
	}
	if !user.Enable {
		c.String(http.StatusForbidden, "OpenVPN account is disabled")
		return
	}
	ib, ok := entitledInboundScoped(user.InboundIds, model.VpnInboundKindOpenVPN, c.Param("inbound"), user.EffectiveScope())
	if !ok || !ib.Enable {
		c.String(http.StatusNotFound, "OpenVPN profile not found for this subscription")
		return
	}
	conf, err := service.NewOpenVPNService().GetClientConfigForInbound(user, ib)
	if err != nil {
		c.String(http.StatusInternalServerError, "failed to generate configuration: "+err.Error())
		return
	}
	setNoCacheHeaders(c)
	c.Header("Content-Type", "application/x-openvpn-profile")
	c.Header("Content-Disposition", fmt.Sprintf("attachment; filename=\"%s-%s.ovpn\"", user.Name, ib.Name))
	c.String(http.StatusOK, conf)
}

// subOpenVPNAllInOne serves the merged profile (/{subid}/openvpn-all.ovpn):
// the first compatible entitled inbound's profile plus remote lines for
// the other compatible ones (failover inside a single import).
func (a *SUBController) subOpenVPNAllInOne(c *gin.Context) {
	subId := c.Param("subid")
	user := a.resolveOpenVPNUserForSub(c, subId)
	if user == nil {
		c.String(http.StatusNotFound, "OpenVPN profile not found for this subscription")
		return
	}
	if !user.Enable {
		c.String(http.StatusForbidden, "OpenVPN account is disabled")
		return
	}
	conf, _, err := service.NewOpenVPNService().BuildAllInOneProfile(user)
	if err != nil || conf == "" {
		c.String(http.StatusNotFound, "OpenVPN profile not found for this subscription")
		return
	}
	setNoCacheHeaders(c)
	c.Header("Content-Type", "application/x-openvpn-profile")
	c.Header("Content-Disposition", fmt.Sprintf("attachment; filename=\"%s-all.ovpn\"", user.Name))
	c.String(http.StatusOK, conf)
}

// subOpenConnectQR renders a QR code of one entitled OpenConnect inbound's
// connect URL (/{subid}/openconnect-qr?inbound=<name>) so AnyConnect /
// OpenConnect clients can scan-to-connect.
func (a *SUBController) subOpenConnectQR(c *gin.Context) {
	subId := c.Param("subid")
	identity := a.resolveModuleIdentityForSub(c, subId)
	ocUser := identity.oc
	if ocUser == nil {
		c.String(http.StatusNotFound, "OpenConnect profile not found for this subscription")
		return
	}
	if !ocUser.Enable {
		c.String(http.StatusForbidden, "OpenConnect account is disabled")
		return
	}
	ib, ok := entitledInbound(ocUser.InboundIds, model.VpnInboundKindOpenConnect, c.Query("inbound"))
	if !ok || !ib.Enable {
		c.String(http.StatusNotFound, "OpenConnect profile not found for this subscription")
		return
	}
	host, port := service.NewOpenConnectService().ConnectHostPort(ib)
	connectURL := fmt.Sprintf("https://%s:%s", host, port)
	png, err := qrcode.Encode(connectURL, qrcode.Medium, 256)
	if err != nil {
		c.String(http.StatusInternalServerError, "failed to generate QR code")
		return
	}
	setNoCacheHeaders(c)
	c.Data(http.StatusOK, "image/png", png)
}

// resolveIKEv2InboundForSub resolves the ?inbound= reference for the IKEv2
// artifact handlers and checks the L2TP user's entitlement.
func (a *SUBController) resolveIKEv2InboundForSub(c *gin.Context, user *model.L2TPUser) (*model.VpnInbound, bool) {
	svc := service.NewL2TPService()
	ib, err := svc.ResolveIPSecInbound(model.VpnInboundKindIKEv2, c.Query("inbound"))
	if err != nil || ib == nil {
		return nil, false
	}
	all, err := service.NewVpnInboundService().ListInbounds("")
	if err != nil {
		return nil, false
	}
	if !service.UserEntitledTo(user.InboundIds, ib, all) {
		return nil, false
	}
	return ib, true
}

func (a *SUBController) l2tpUserForSub(c *gin.Context) *model.L2TPUser {
	identity := a.resolveModuleIdentityForSub(c, c.Param("subid"))
	if identity.l2tp == nil {
		c.String(http.StatusNotFound, "IPsec profile not found for this subscription")
		return nil
	}
	if !identity.l2tp.Enable {
		c.String(http.StatusForbidden, "IPsec account is disabled")
		return nil
	}
	return identity.l2tp
}

// subIKEv2MobileConfig serves the per-inbound IKEv2 Apple profile
// (/{subid}/ikev2.mobileconfig?inbound=<name>), CA certificate included.
func (a *SUBController) subIKEv2MobileConfig(c *gin.Context) {
	user := a.l2tpUserForSub(c)
	if user == nil {
		return
	}
	ib, ok := a.resolveIKEv2InboundForSub(c, user)
	if !ok || !ib.Enable {
		c.String(http.StatusNotFound, "IPsec profile not found for this subscription")
		return
	}
	conf, err := service.NewL2TPService().GenerateIKEv2MobileConfigFor(user, ib)
	if err != nil {
		c.String(http.StatusInternalServerError, "failed to generate configuration: "+err.Error())
		return
	}
	setNoCacheHeaders(c)
	c.Header("Content-Type", "application/x-apple-aspen-config")
	c.Header("Content-Disposition", fmt.Sprintf("attachment; filename=\"%s-%s.mobileconfig\"", user.Name, ib.Name))
	c.String(http.StatusOK, conf)
}

// subIKEv2Sswan serves the per-inbound strongSwan Android profile
// (/{subid}/ikev2.sswan?inbound=<name>).
func (a *SUBController) subIKEv2Sswan(c *gin.Context) {
	user := a.l2tpUserForSub(c)
	if user == nil {
		return
	}
	ib, ok := a.resolveIKEv2InboundForSub(c, user)
	if !ok || !ib.Enable {
		c.String(http.StatusNotFound, "IPsec profile not found for this subscription")
		return
	}
	conf, err := service.NewL2TPService().GenerateSSwanProfileFor(user, ib)
	if err != nil {
		c.String(http.StatusInternalServerError, "failed to generate configuration: "+err.Error())
		return
	}
	setNoCacheHeaders(c)
	c.Header("Content-Type", "application/octet-stream")
	c.Header("Content-Disposition", fmt.Sprintf("attachment; filename=\"%s-%s.sswan\"", user.Name, ib.Name))
	c.String(http.StatusOK, conf)
}

// subIKEv2Script serves the per-inbound Windows PowerShell setup script
// for IKEv2 (/{subid}/ikev2.ps1?inbound=<name>).
func (a *SUBController) subIKEv2Script(c *gin.Context) {
	user := a.l2tpUserForSub(c)
	if user == nil {
		return
	}
	ib, ok := a.resolveIKEv2InboundForSub(c, user)
	if !ok || !ib.Enable {
		c.String(http.StatusNotFound, "IPsec profile not found for this subscription")
		return
	}
	conf, err := service.NewL2TPService().GenerateIKEv2ScriptFor(user, ib)
	if err != nil {
		c.String(http.StatusInternalServerError, "failed to generate script: "+err.Error())
		return
	}
	setNoCacheHeaders(c)
	c.Header("Content-Type", "text/plain; charset=utf-8")
	c.Header("Content-Disposition", fmt.Sprintf("attachment; filename=\"%s-%s-ikev2.ps1\"", user.Name, ib.Name))
	c.String(http.StatusOK, conf)
}

// subL2TPScript serves the Windows PowerShell setup script for L2TP
// (/{subid}/l2tp.ps1), using the L2TP inbound's per-inbound PSK.
func (a *SUBController) subL2TPScript(c *gin.Context) {
	user := a.l2tpUserForSub(c)
	if user == nil {
		return
	}
	conf, err := service.NewL2TPService().GenerateL2TPScriptFor(user)
	if err != nil {
		c.String(http.StatusInternalServerError, "failed to generate script: "+err.Error())
		return
	}
	setNoCacheHeaders(c)
	c.Header("Content-Type", "text/plain; charset=utf-8")
	c.Header("Content-Disposition", fmt.Sprintf("attachment; filename=\"%s-l2tp.ps1\"", user.Name))
	c.String(http.StatusOK, conf)
}
