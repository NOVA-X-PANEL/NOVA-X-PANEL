package controller

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/mhsanaei/3x-ui/v3/internal/database"
	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
	"github.com/mhsanaei/3x-ui/v3/internal/logger"
	"github.com/mhsanaei/3x-ui/v3/internal/web/entity"
	"github.com/mhsanaei/3x-ui/v3/internal/web/service"
	"github.com/mhsanaei/3x-ui/v3/internal/web/session"
	"github.com/mhsanaei/3x-ui/v3/internal/web/websocket"

	"github.com/gin-gonic/gin"
)

func notifyClientsChanged() {
	websocket.BroadcastInvalidate(websocket.MessageTypeClients)
}

func parseInboundIdsQuery(raw string) []int {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	ids := make([]int, 0, len(parts))
	for _, p := range parts {
		if id, err := strconv.Atoi(strings.TrimSpace(p)); err == nil {
			ids = append(ids, id)
		}
	}
	return ids
}

type ClientController struct {
	clientService  service.ClientService
	inboundService service.InboundService
	xrayService    service.XrayService
	settingService service.SettingService
	openvpnService *service.OpenVPNService
	unifiedService *service.UnifiedClientService
	happGenerator  service.HappLinkGenerator
}

func NewClientController(g *gin.RouterGroup) *ClientController {
	a := &ClientController{}
	a.openvpnService = service.NewOpenVPNService()
	a.unifiedService = service.NewUnifiedClientService()
	a.happGenerator = service.NewHappService(&a.clientService, &a.settingService)
	a.initRouter(g)
	return a
}

func (a *ClientController) initRouter(g *gin.RouterGroup) {
	// The clients list had no permission gate at all: a role without users.read
	// silently received an empty list instead of a refusal, which is
	// indistinguishable from "there are no clients". Read or read_simple may
	// list; the scope below still narrows the rows.
	// Every route needs a permission gate. Most of these previously had none, so
	// any account that could log in — including a role with no client grants at
	// all — could create, import, enable/disable, reset, detach or delete clients.
	// The gates below match the actions the role editor exposes for "clients"
	// (stored under "users"). Ownership is narrowed separately, inside the
	// handlers, so an "own"-scoped role still only reaches its own records.
	clientsRead := requireAnyPanelPermission(
		panelPermissionRequirement{Section: "clients", Permission: "view"},
		panelPermissionRequirement{Section: "clients", Permission: "viewSimple"},
	)
	clientsCreate := requirePanelPermission("clients", "create")
	clientsUpdate := requirePanelPermission("clients", "update")
	clientsDelete := requirePanelPermission("clients", "delete")
	clientsReset := requirePanelPermission("clients", "resetUsage")

	g.GET("/list", clientsRead, a.list)
	g.GET("/list/paged", clientsRead, a.listPaged)
	g.GET("/get/:email", clientsRead, a.get)
	g.GET("/get/tgId/:tgId", clientsRead, a.getByTgId)
	g.GET("/traffic/:email", clientsRead, a.getTrafficByEmail)
	g.GET("/subLinks/:subId", clientsRead, a.getSubLinks)
	g.GET("/subUrl/:subId", clientsRead, a.getSubUrl)
	g.GET("/links/:email", clientsRead, a.getClientLinks)
	g.POST("/happLink/:id", clientsRead, a.generateHappLink)

	g.POST("/add", clientsCreate, a.create)
	g.POST("/renewalPreview", clientsRead, a.renewalPreview)
	g.POST("/update/:email", clientsUpdate, a.update)
	g.POST("/:email/transfer", requireOwnerRole(), a.transferToAdmin)
	g.POST("/del/:email", clientsDelete, a.delete)
	g.POST("/:email/revokeSub", clientsUpdate, a.revokeSub)
	g.POST("/:email/attach", clientsUpdate, a.attach)
	g.POST("/:email/detach", clientsUpdate, a.detach)
	g.POST("/:email/externalLinks", clientsUpdate, a.setExternalLinks)
	g.GET("/export", clientsRead, a.export)
	g.POST("/import", clientsCreate, a.importClients)
	g.POST("/delOrphans", clientsDelete, a.delOrphans)
	g.POST("/resetAllTraffics", clientsReset, a.resetAllTraffics)
	g.POST("/delDepleted", clientsDelete, a.delDepleted)
	g.POST("/bulkAdjust", clientsUpdate, a.bulkAdjust)
	g.POST("/bulkEnable", clientsUpdate, a.bulkEnable)
	g.POST("/bulkDisable", clientsUpdate, a.bulkDisable)
	g.POST("/bulkDel", clientsDelete, a.bulkDelete)
	g.POST("/bulkCreate", clientsCreate, a.bulkCreate)
	g.POST("/bulkAttach", clientsUpdate, a.bulkAttach)
	g.POST("/bulkDetach", clientsUpdate, a.bulkDetach)
	g.POST("/bulkResetTraffic", clientsReset, a.bulkResetTraffic)
	g.POST("/resetTraffic/:email", clientsReset, a.resetTrafficByEmail)
	g.POST("/updateTraffic/:email", clientsUpdate, a.updateTrafficByEmail)
	g.POST("/ips/:email", clientsRead, a.getIps)
	g.POST("/clearIps/:email", clientsUpdate, a.clearIps)
	g.POST("/hwids/:email", clientsRead, a.getHwids)
	g.DELETE("/hwids/:email", clientsUpdate, a.clearHwids)
	g.DELETE("/hwids/:email/:id", clientsUpdate, a.deleteHwid)
	g.POST("/onlines", clientsRead, a.onlines)
	g.POST("/onlinesByGuid", clientsRead, a.onlinesByGuid)
	g.POST("/clientIpsByGuid", clientsRead, a.clientIpsByGuid)
	g.POST("/activeInbounds", clientsRead, a.activeInbounds)
	g.POST("/lastOnline", clientsRead, a.lastOnline)
}

// clientScope resolves the RBAC scope for the acting account. Unit tests mount
// this controller without the session middleware, so a missing user in test
// mode keeps full access; production always resolves through the session.
func (a *ClientController) clientScope(c *gin.Context, permission string) service.ClientAccessScope {
	// Panel-wide API tokens (monitor / node-sync / the settings page) have no
	// panel account, so scoping them by owner would silently turn node sync into
	// a no-op; they keep full scope and are constrained by enforceTokenScope.
	// A token minted by an admin *is* bound to an account, and falls through so
	// that account's role narrows it exactly as it does for a browser session.
	if c.GetBool("api_authed") && c.GetInt("api_token_admin_id") <= 0 {
		return service.ClientAccessScope{Mode: service.ClientAccessAll}
	}

	user := a.loginUser(c)
	if user == nil && gin.Mode() == gin.TestMode && !c.GetBool("api_authed") {
		return service.ClientAccessScope{Mode: service.ClientAccessAll}
	}
	scope := a.clientService.ClientScopeFor(user, permission)
	// The read gate permits either full or simple view; resolve the same grant
	// here rather than returning an empty list for a simple-view-only role.
	if permission == "view" && scope.Mode == service.ClientAccessNone {
		return a.clientService.ClientScopeFor(user, "view_simple")
	}
	return scope
}

func (a *ClientController) loginUser(c *gin.Context) *model.User {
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

// isOwnerAccount distinguishes the Owner role from ordinary panel accounts.
// Ownership decisions must use the role flag rather than RoleId: role IDs are
// database values and are not a stable indication of Owner status.
func isOwnerAccount(user *model.User) bool {
	role, err := adminRoleOf(user)
	return err == nil && role != nil && role.OwnerRole
}

// forceCreateOwnership binds every client created through a panel account to
// that account. The Owner may intentionally assign a client to another admin
// (or leave it unassigned); non-Owner accounts never trust ownerAdminId from
// the request body.
func forceCreateOwnership(user *model.User, ownerAdminID *int64) {
	if user == nil || isOwnerAccount(user) {
		return
	}
	*ownerAdminID = int64(user.Id)
}

// requireGlobalClientScope allows a call that touches every client at once only
// when the acting scope covers every client. An "own" or "none" scoped role must
// not be able to wipe another admin's traffic by calling a bulk endpoint.
func (a *ClientController) requireGlobalClientScope(c *gin.Context, permission string) bool {
	if c.GetBool("api_authed") && c.GetInt("api_token_admin_id") <= 0 {
		return true
	}
	if a.loginUser(c) == nil && gin.Mode() == gin.TestMode && !c.GetBool("api_authed") {
		return true
	}
	if !service.ScopeRestrictsClients(a.clientScope(c, permission)) {
		return true
	}
	pureJsonMsg(c, http.StatusForbidden, false, "this operation requires access to every client")
	return false
}

// requireClientInScope loads a client by email and aborts when the acting
// account may not touch it, so a scoped admin cannot address another admin's
// client by guessing its address.
func (a *ClientController) requireClientInScope(c *gin.Context, email string, permission string) (*model.ClientRecord, bool) {
	rec, err := a.clientService.RequireClientForScopeByEmail(a.clientScope(c, permission), email)
	if err != nil {
		jsonMsg(c, I18nWeb(c, "get"), err)
		return nil, false
	}
	return rec, true
}

// scopeEmails narrows a request's email list to what the scope allows.
func (a *ClientController) scopeEmails(c *gin.Context, emails []string, permission string) []string {
	return service.FilterClientEmailsForScope(a.clientScope(c, permission), emails)
}

// requireClientInScopeBySubID and requireClientInScopeByID are the same check as
// requireClientInScope for the two routes that address a client by something other
// than its email: the subscription id, and a numeric id.
//
// Both were reachable without any scope check, which made the scoping on the
// email-addressed routes decorative — a restricted role could read a client's
// subscription links or its Happ link through them instead. A sub id is an opaque
// token, but it is rendered into subscription URLs the admin can see, and an id is
// simply countable.
func (a *ClientController) requireClientInScopeBySubID(c *gin.Context, subID string, permission string) (*model.ClientRecord, bool) {
	scope := a.clientScope(c, permission)
	if !service.ScopeRestrictsClients(scope) {
		// Nothing is hidden from this caller, so there is nothing to deny and no
		// reason to spend a query finding that out.
		return nil, true
	}
	rec, err := a.clientService.RequireClientForScopeBySubID(scope, subID)
	if err != nil {
		jsonMsg(c, I18nWeb(c, "get"), err)
		return nil, false
	}
	return rec, true
}

func (a *ClientController) requireClientInScopeByID(c *gin.Context, id int, permission string) (*model.ClientRecord, bool) {
	scope := a.clientScope(c, permission)
	if !service.ScopeRestrictsClients(scope) {
		return nil, true
	}
	rec, err := a.clientService.RequireClientForScopeByID(scope, id)
	if err != nil {
		jsonMsg(c, I18nWeb(c, "get"), err)
		return nil, false
	}
	return rec, true
}

func (a *ClientController) list(c *gin.Context) {
	rows, err := a.clientService.ListForScope(a.clientScope(c, "view"))
	if err != nil {
		jsonMsg(c, I18nWeb(c, "pages.inbounds.toasts.obtain"), err)
		return
	}
	jsonObj(c, rows, nil)
}

func (a *ClientController) renewalPreview(c *gin.Context) {
	var request service.ClientRenewalPreviewRequest
	if err := c.ShouldBindJSON(&request); err != nil {
		jsonObj(c, nil, err)
		return
	}
	preview, err := a.clientService.PreviewRenewal(request, &a.settingService)
	jsonObj(c, preview, err)
}

func (a *ClientController) listPaged(c *gin.Context) {
	var params service.ClientPageParams
	if err := c.ShouldBindQuery(&params); err != nil {
		jsonMsg(c, I18nWeb(c, "pages.inbounds.toasts.obtain"), err)
		return
	}
	// The scope goes into the query, not over the result.
	//
	// Filtering the returned page in Go could not have been correct even when it
	// did run: the database had already paged over every client on the panel, so a
	// scoped admin saw pages of other people's rows reduced to one or two, a total
	// that was really the size of the page, and summary counters for the whole
	// panel. Worse, it did not run at all for a role restricted to some inbounds
	// but not to a group or an owner — the guard only tested the group and
	// ownership dimensions — which is exactly the role this was reported for: an
	// admin allowed to see one inbound saw every client on the panel.
	resp, err := a.clientService.ListPaged(&a.inboundService, &a.settingService, params, a.clientScope(c, "view"))
	if err != nil {
		jsonMsg(c, I18nWeb(c, "pages.inbounds.toasts.obtain"), err)
		return
	}
	jsonObj(c, resp, nil)
}

func (a *ClientController) buildClientPayload(host string, rec *model.ClientRecord) (gin.H, error) {
	inboundIds, err := a.clientService.GetInboundIdsForRecord(rec.Id)
	if err != nil {
		return nil, err
	}
	externalLinks, err := a.clientService.GetExternalLinksForRecord(rec.Id)
	if err != nil {
		return nil, err
	}
	flow, err := a.clientService.EffectiveFlow(nil, rec.Id)
	if err != nil {
		return nil, err
	}
	rec.Flow = flow
	var usedTraffic int64
	if t, tErr := a.inboundService.GetClientTrafficByEmail(rec.Email); tErr == nil && t != nil {
		usedTraffic = t.Up + t.Down
	}
	// D1: fold the module usage in, like the subscription /info fold —
	// the Xray row alone is 0 for a folded identity.
	if mu, md := a.unifiedService.ModuleUsageForIdentity(rec.SubID, rec.Email); mu != 0 || md != 0 {
		usedTraffic += mu + md
	}
	tunnelAllowedIPs, err := a.clientService.TunnelAllowedIPsByInbound(&a.inboundService, rec.Email, inboundIds)
	if err != nil {
		return nil, err
	}
	// Additive: the client's VPN module attachments, so the edit form
	// can pre-select them in the same picker as the Xray inbounds.
	vpnInboundIds, err := a.unifiedService.GetClientVpnAttachments(rec.SubID, rec.Email)
	if err != nil {
		return nil, err
	}
	subUrl := a.settingService.BuildFullSubURL(host, rec.SubID)
	payload := gin.H{
		"client":           rec,
		"inboundIds":       inboundIds,
		"externalLinks":    externalLinks,
		"usedTraffic":      usedTraffic,
		"tunnelAllowedIPs": tunnelAllowedIPs,
		"vpnInboundIds":    vpnInboundIds,
		"subUrl":           subUrl,
	}
	// Additive: the OpenVPN row's current credentials, so the edit form
	// can show the username (fixed) and prefill the password field.
	if creds, ok := a.unifiedService.GetClientOpenVPNCredentials(rec.SubID, rec.Email); ok {
		payload["vpnCredentials"] = gin.H{"openvpn": creds}
	}
	return payload, nil
}

// moduleOnlyScopeGate resolves the module-only fallback for the
// record-addressed handlers: it reports whether the identity has VPN
// module rows, writing the standard not-found response when it has
// none or the caller's scope cannot see them. Handlers call it only
// after the Xray record lookup missed.
func (a *ClientController) moduleOnlyScopeGate(c *gin.Context, email string, permission string) bool {
	exists, inScope := service.ModuleIdentityInScope(a.clientScope(c, permission), email)
	if !exists || !inScope {
		jsonMsg(c, I18nWeb(c, "get"), errors.New("client not found or not permitted"))
		return false
	}
	return true
}

func (a *ClientController) get(c *gin.Context) {
	email := c.Param("email")
	rec, err := a.clientService.GetRecordByEmail(nil, email)
	if err != nil {
		// No Xray record: the identity may still exist as VPN module
		// rows only (created from a module page). Serve the same
		// payload shape synthesized from those rows.
		if !a.moduleOnlyScopeGate(c, email, "view") {
			return
		}
		view, ok := service.GetModuleClientView(email)
		if !ok {
			jsonMsg(c, I18nWeb(c, "pages.inbounds.toasts.obtain"), err)
			return
		}
		vpnInboundIds, attErr := a.unifiedService.GetClientVpnAttachments(view.SubId, email)
		if attErr != nil {
			jsonMsg(c, I18nWeb(c, "pages.inbounds.toasts.obtain"), attErr)
			return
		}
		payload := gin.H{
			"client": gin.H{
				"email":      view.Key,
				"subId":      view.SubId,
				"enable":     view.Enable,
				"totalGB":    view.TotalGB,
				"expiryTime": view.ExpiryTime,
				"limitIp":    view.LimitIP,
			},
			"inboundIds":       []int{},
			"externalLinks":    []any{},
			"usedTraffic":      view.UsedBytes,
			"tunnelAllowedIPs": gin.H{},
			"vpnInboundIds":    vpnInboundIds,
			"subUrl":           a.settingService.BuildFullSubURL(resolveHost(c), view.SubId),
			"moduleOnly":       true,
		}
		if creds, ok := a.unifiedService.GetClientOpenVPNCredentials(view.SubId, email); ok {
			payload["vpnCredentials"] = gin.H{"openvpn": creds}
		}
		jsonObj(c, payload, nil)
		return
	}
	if _, ok := a.requireClientInScope(c, email, "view"); !ok {
		return
	}
	payload, err := a.buildClientPayload(resolveHost(c), rec)
	if err != nil {
		jsonMsg(c, I18nWeb(c, "pages.inbounds.toasts.obtain"), err)
		return
	}
	jsonObj(c, payload, nil)
}

func (a *ClientController) getByTgId(c *gin.Context) {
	tgIdStr := c.Param("tgId")
	tgId, err := strconv.ParseInt(tgIdStr, 10, 64)
	if err != nil {
		jsonMsg(c, I18nWeb(c, "pages.inbounds.toasts.obtain"), err)
		return
	}
	records, err := a.clientService.GetRecordsByTgID(tgId)
	if err != nil {
		jsonMsg(c, I18nWeb(c, "pages.inbounds.toasts.obtain"), err)
		return
	}
	// A telegram id can match several clients, so the result is narrowed rather
	// than rejected: the caller sees the ones their role allows.
	records = service.FilterRecordsForScope(a.clientScope(c, "view"), records)
	results := make([]gin.H, 0, len(records))
	host := resolveHost(c)
	for _, rec := range records {
		payload, err := a.buildClientPayload(host, rec)
		if err != nil {
			jsonMsg(c, I18nWeb(c, "get"), err)
			return
		}
		results = append(results, payload)
	}
	jsonObj(c, results, nil)
}

// stampOwnerForPayloads records the acting account as the owner of freshly
// created clients, the same way the single-client create does.
func (a *ClientController) stampOwnerForPayloads(c *gin.Context, payloads []service.ClientCreatePayload) {
	user := a.loginUser(c)
	if user == nil {
		return
	}
	emails := make([]string, 0, len(payloads))
	for _, p := range payloads {
		if p.Client.Email != "" {
			emails = append(emails, p.Client.Email)
		}
	}
	if len(emails) == 0 {
		return
	}
	if err := a.clientService.AssignOwnerAdmin(emails, user.Id); err != nil {
		logger.Warning("failed to stamp client owners:", err)
	}
}

// requireInboundsInScope rejects a call that would place or attach a client on an
// inbound the acting role may not use. The role editor's "Allowed Inbounds" is
// documented as restricting exactly this, but nothing enforced it: a role limited
// to one inbound could still create clients on every other one.
func (a *ClientController) requireInboundsInScope(c *gin.Context, permission string, inboundIds []int) bool {
	if len(inboundIds) == 0 {
		return true
	}
	scope := a.clientScope(c, permission)
	if scope.Mode == service.ClientAccessNone {
		// The route's own permission gate already refused this call, so there is
		// nothing extra to decide here.
		return true
	}
	if service.ClientInboundsAllowedForScope(scope, inboundIds) {
		return true
	}
	pureJsonMsg(c, http.StatusForbidden, false, "inbounds not allowed for this role")
	return false
}

// vpnKindSection maps a VPN inbound kind to the panel permission
// section that governs its module (IKEv2 and L2TP share the l2tp
// section, mirroring the module controllers).
func vpnKindSection(kind string) string {
	switch kind {
	case model.VpnInboundKindOpenVPN:
		return "openvpn"
	case model.VpnInboundKindOpenConnect:
		return "openconnect"
	default:
		return "l2tp"
	}
}

func sameIdSet(a, b []int) bool {
	if len(a) != len(b) {
		return false
	}
	seen := make(map[int]bool, len(a))
	for _, id := range a {
		seen[id] = true
	}
	for _, id := range b {
		if !seen[id] {
			return false
		}
	}
	return true
}

// requireVpnKindsInScope rejects a Clients-form VPN selection the
// acting account has no module grant for. Creating module rows rides
// on the module's "create" grant; an edit sync rides on "update", and
// only for kinds whose attachment actually changes, so an admin
// without module grants can still save an unrelated edit.
func (a *ClientController) requireVpnKindsInScope(c *gin.Context, sel, current *service.ClientVpnInboundSelection, permission string) bool {
	for _, kind := range []string{
		model.VpnInboundKindOpenVPN,
		model.VpnInboundKindOpenConnect,
		model.VpnInboundKindIKEv2,
		model.VpnInboundKindL2TP,
	} {
		if !sel.Present(kind) {
			continue
		}
		changed := len(sel.Ids(kind)) > 0
		if current != nil {
			changed = !sameIdSet(sel.Ids(kind), current.Ids(kind))
		}
		if !changed {
			continue
		}
		if panelModuleScope(c, vpnKindSection(kind), permission).Mode == 0 {
			pureJsonMsg(c, http.StatusForbidden, false, "no permission to manage "+kind+" clients")
			return false
		}
	}
	return true
}

func (a *ClientController) create(c *gin.Context) {
	var payload service.ClientCreatePayload
	if err := c.ShouldBindJSON(&payload); err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}

	// A VPN module selection makes this a unified create: the Xray
	// client may then legitimately have zero Xray inbounds (a VPN-only
	// client), and the module rows are provisioned after it.
	wantVpn := payload.VpnInboundIds != nil && payload.VpnInboundIds.Any()
	if wantVpn {
		payload.AllowNoInbounds = true
		if !a.requireVpnKindsInScope(c, payload.VpnInboundIds, nil, "create") {
			return
		}
		// Explicit OpenVPN credentials are a pair: a username without
		// a password (or the reverse) would silently fall back to a
		// derived/generated half, which is exactly what the explicit
		// fields exist to prevent.
		if oc := payload.VpnCredentials.OpenVPNOrNil(); oc != nil {
			if (oc.Username == "") != (oc.Password == "") {
				jsonMsg(c, I18nWeb(c, "somethingWentWrong"), errors.New("OpenVPN username and password must be provided together"))
				return
			}
		}
	}

	user := a.loginUser(c)
	if user != nil {
		if err := a.clientService.ValidateClientCreationForAdmin(user, 1); err != nil {
			jsonMsg(c, err.Error(), err)
			return
		}
		if err := a.clientService.ValidateClientTrafficForAdmin(user, payload.Client.TotalGB); err != nil {
			jsonMsg(c, err.Error(), err)
			return
		}
		forceCreateOwnership(user, &payload.Client.OwnerAdminId)
	}
	if !a.requireInboundsInScope(c, "create", payload.InboundIds) {
		return
	}

	needRestart, err := a.clientService.Create(&a.inboundService, &payload)
	// Flagged before the error check: a partly-applied create leaves clients
	// committed on the inbounds that succeeded, and those still need the restart.
	if needRestart {
		a.xrayService.SetToNeedRestart()
	}
	// A partly-applied call committed real clients; a rejected one touched
	// nothing, and broadcasting those would refetch every panel for nothing.
	if needRestart || err == nil {
		notifyClientsChanged()
	}
	if err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}

	// Stamp ownership so an "own"-scoped role only ever sees what it created.
	if user != nil && payload.Client.Email != "" {
		if stampErr := a.clientService.AssignOwnerAdmin([]string{payload.Client.Email}, user.Id); stampErr != nil {
			logger.Warning("failed to stamp client owner:", stampErr)
		}
	}

	subId := payload.Client.SubID
	if subId == "" {
		if rec, _ := a.clientService.GetRecordByEmail(nil, payload.Client.Email); rec != nil {
			subId = rec.SubID
		}
	}
	subUrl := a.settingService.BuildFullSubURL(resolveHost(c), subId)

	if payload.EnableOpenVPN && payload.Client.Email != "" {
		totalGB := int64(0)
		if payload.Client.TotalGB > 0 {
			totalGB = payload.Client.TotalGB / (1024 * 1024 * 1024)
			if totalGB == 0 && payload.Client.TotalGB > 0 {
				totalGB = 1
			}
		}
		ovpnPassword := strings.TrimSpace(payload.OpenVPNPassword)
		if ovpnPassword == "" {
			if payload.Client.Password != "" {
				ovpnPassword = payload.Client.Password
			} else {
				ovpnPassword = service.RandomOpenVPNSubId()[:8]
			}
		}
		ovpnName := service.SanitizeOpenVPNClientName(payload.Client.Email, subId)
		ownerId := 0
		if user != nil {
			ownerId = user.Id
		}
		if a.openvpnService != nil {
			if err := a.openvpnService.AddClientWithSub(ovpnName, ovpnPassword, totalGB, payload.Client.ExpiryTime, 0, subId, payload.Client.Email, ownerId); err != nil {
				logger.Warning("failed to create associated openvpn account for client:", err)
			} else {
				logger.Info("successfully created associated openvpn client:", ovpnName, "for subId:", subId)
			}
		}
	}

	if wantVpn {
		ownerId := 0
		if user != nil {
			ownerId = user.Id
		}
		if _, vpnErr := a.unifiedService.AttachModulesToClient(
			payload.Client.Email, subId, payload.VpnPassword,
			payload.Client.TotalGB, payload.Client.ExpiryTime, payload.Client.LimitIP,
			payload.VpnInboundIds, payload.VpnCredentials, ownerId,
		); vpnErr != nil {
			// The Xray client is the primary record and stays; the
			// module rows the unified flow created were rolled back by
			// that flow itself. Name the partial success plainly.
			jsonMsg(c, "client created, but attaching the VPN inbounds failed", vpnErr)
			return
		}
	}

	respObj := gin.H{
		"email":  payload.Client.Email,
		"subId":  subId,
		"subUrl": subUrl,
	}
	if a.inboundService.AnyNodePending(payload.InboundIds) {
		respObj["nodePending"] = true
	}

	jsonMsgObj(c, I18nWeb(c, "pages.inbounds.toasts.inboundClientAddSuccess"), respObj, nil)
}

func (a *ClientController) update(c *gin.Context) {
	email := c.Param("email")
	if _, recErr := a.clientService.GetRecordByEmail(nil, email); recErr != nil {
		// No Xray record: a module-only identity is edited through its
		// module rows (plan, enable, attachments, OpenVPN password).
		a.updateModuleOnly(c, email)
		return
	}
	existing, ok := a.requireClientInScope(c, email, "update")
	if !ok {
		return
	}
	var req struct {
		model.Client
		LimitHwid int `json:"limitHwid"`
		// VpnInboundIds, when present, syncs the client's VPN module
		// rows to the submitted per-kind selection after the Xray-side
		// update. Absent (every non-form caller) leaves module rows
		// untouched.
		VpnInboundIds *service.ClientVpnInboundSelection `json:"vpnInboundIds"`
		// VpnCredentials, when present alongside VpnInboundIds, carries
		// the explicit OpenVPN credentials: on an existing row only the
		// password is applied (the username is the row's identity); on
		// a row the sync creates, both are honoured.
		VpnCredentials *service.ClientVpnCredentials `json:"vpnCredentials"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	user := a.loginUser(c)
	if user != nil {
		if err := a.clientService.ValidateClientTrafficForAdmin(user, req.Client.TotalGB); err != nil {
			jsonMsg(c, err.Error(), err)
			return
		}
		// An ordinary edit is not an ownership transfer. In particular an owner
		// editing another admin's client must not stamp their own account onto it,
		// nor may a supplied ownerAdminId override the stored assignment. Carry it
		// into attached inbound settings as well as the detached record path.
		// Panel-wide node-sync tokens have no user and retain their wire behavior.
		req.Client.OwnerAdminId = existing.OwnerAdminId
	}
	inboundFilter := parseInboundIdsQuery(c.Query("inboundIds"))
	needRestart, err := a.clientService.UpdateByEmail(&a.inboundService, email, req.Client, req.LimitHwid, inboundFilter...)
	// Flagged before the error check: a partly-applied edit leaves the change
	// committed on the inbounds that succeeded, and those still need the restart.
	if needRestart {
		a.xrayService.SetToNeedRestart()
	}
	// A partly-applied call committed real changes; a rejected one touched
	// nothing, and broadcasting those would refetch every panel for nothing.
	if needRestart || err == nil {
		notifyClientsChanged()
	}
	if err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	// The Clients-page toggle (useClients.ts setEnable) sends full
	// client fields but NO vpnInboundIds, so without this the enable
	// flip never reached the VPN module rows: a "disabled" client kept
	// its IKEv2 SA and L2TP PPP alive and could dial fresh (the matrix
	// FAIL). BulkSetEnable already flips the module identity (D3); do
	// the same here whenever the flag actually changed. The Xray-side
	// update stands even if the module flip fails — the failure is
	// logged, like the bulk path.
	if req.Client.Enable != existing.Enable && a.unifiedService != nil {
		emailKey := email
		if strings.TrimSpace(req.Client.Email) != "" {
			emailKey = req.Client.Email
		}
		if changed, setErr := a.unifiedService.SetModuleIdentityEnable(emailKey, req.Client.Enable); setErr != nil {
			logger.Warningf("client update: module identity enable flip failed for %s: %v", emailKey, setErr)
		} else if changed > 0 {
			logger.Infof("client update: flipped %d module rows for %s to enable=%v", changed, emailKey, req.Client.Enable)
		}
	}
	if req.VpnInboundIds != nil {
		emailKey := email
		if strings.TrimSpace(req.Client.Email) != "" {
			emailKey = req.Client.Email
		}
		rec, recErr := a.clientService.GetRecordByEmail(nil, emailKey)
		if recErr != nil {
			jsonMsg(c, I18nWeb(c, "somethingWentWrong"), recErr)
			return
		}
		current, curErr := a.unifiedService.GetClientVpnAttachments(rec.SubID, rec.Email)
		if curErr != nil {
			jsonMsg(c, I18nWeb(c, "somethingWentWrong"), curErr)
			return
		}
		if !a.requireVpnKindsInScope(c, req.VpnInboundIds, current, "update") {
			return
		}
		ownerId := 0
		if user != nil {
			ownerId = user.Id
		}
		if syncErr := a.unifiedService.SyncClientVpnAttachments(
			rec.SubID, rec.Email, req.VpnInboundIds, req.VpnCredentials,
			req.Client.TotalGB, req.Client.ExpiryTime, req.Client.LimitIP, ownerId,
		); syncErr != nil {
			// The Xray-side update stands (it is the primary record);
			// name the partial success plainly.
			jsonMsg(c, "client updated, but syncing the VPN inbounds failed", syncErr)
			return
		}
	}
	jsonMsgObj(c, I18nWeb(c, "pages.inbounds.toasts.inboundClientUpdateSuccess"), pendingNodeObj(a.clientService.HasPendingNode(&a.inboundService, email)), nil)
}

// transferToAdmin is separate from ordinary client editing: only the Owner
// may change ownership, and the target must be able to see the client under
// its existing group/inbound access rules.
func (a *ClientController) transferToAdmin(c *gin.Context) {
	actor, role, ok := loginActiveAdminRole(c)
	if !ok {
		return
	}
	if role == nil || !role.OwnerRole {
		pureJsonMsg(c, http.StatusForbidden, false, "only the owner may transfer clients")
		return
	}

	var req struct {
		AdminID int `json:"adminId"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		jsonMsg(c, "transfer client", err)
		return
	}
	if req.AdminID <= 0 {
		jsonMsg(c, "transfer client", errors.New("target admin is required"))
		return
	}

	db := database.GetDB()
	if db == nil {
		jsonMsg(c, "transfer client", errors.New("database is not initialized"))
		return
	}
	var target model.User
	if err := db.Where("id = ?", req.AdminID).First(&target).Error; err != nil {
		jsonMsg(c, "transfer client", errors.New("target admin not found"))
		return
	}
	if target.Status != "" && target.Status != model.AdminStatusActive {
		jsonMsg(c, "transfer client", errors.New("target admin is disabled"))
		return
	}
	targetRole, err := adminRoleOf(&target)
	if err != nil {
		jsonMsg(c, "transfer client", errors.New("target admin role not found"))
		return
	}
	if targetRole.OwnerRole {
		jsonMsg(c, "transfer client", errors.New("target must be a non-owner admin"))
		return
	}

	email := c.Param("email")
	record, err := a.clientService.GetRecordByEmail(nil, email)
	if err != nil {
		jsonMsg(c, I18nWeb(c, "get"), err)
		return
	}
	inboundIDs, err := a.clientService.GetInboundIdsForRecord(record.Id)
	if err != nil {
		jsonMsg(c, "transfer client", err)
		return
	}
	candidate := *record
	candidate.OwnerAdminId = int64(target.Id)
	visible := false
	for _, permission := range []string{"view", "view_simple"} {
		scope := service.ClientAccessScopeForAdmin(&target, permission)
		if service.ClientRecordAllowed(scope, &candidate, inboundIDs) {
			visible = true
			break
		}
	}
	if !visible {
		jsonMsg(c, "transfer client", errors.New("target admin cannot view this client with its current role and access rules"))
		return
	}
	if record.OwnerAdminId != int64(target.Id) {
		if err := a.clientService.ValidateClientTransferForAdmin(&target); err != nil {
			jsonMsg(c, "transfer client", err)
			return
		}
	}

	previousOwner, err := a.clientService.TransferClientToAdmin(email, &target)
	if err != nil {
		jsonMsg(c, "transfer client", err)
		return
	}
	actorName := "owner"
	if actor != nil && actor.Username != "" {
		actorName = actor.Username
	}
	logger.Infof("client ownership transferred: actor=%q client=%q from_admin_id=%d to_admin_id=%d", actorName, record.Email, previousOwner, target.Id)
	notifyClientsChanged()
	jsonMsgObj(c, "client transferred to admin", gin.H{
		"email":              record.Email,
		"ownerAdminId":       target.Id,
		"ownerAdminUsername": target.Username,
	}, nil)
}

// updateModuleOnly applies an edit-form submission to a module-only
// identity. The module rows are the client: the submitted plan and
// enable flag land on them, the attachment selection syncs, and an
// explicit OpenVPN password is applied (the username stays fixed —
// it is the row's identity).
func (a *ClientController) updateModuleOnly(c *gin.Context, email string) {
	if !a.moduleOnlyScopeGate(c, email, "update") {
		return
	}
	view, ok := service.GetModuleClientView(email)
	if !ok {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), errors.New("client not found or not permitted"))
		return
	}
	var req struct {
		model.Client
		LimitHwid      int                                `json:"limitHwid"`
		VpnInboundIds  *service.ClientVpnInboundSelection `json:"vpnInboundIds"`
		VpnCredentials *service.ClientVpnCredentials      `json:"vpnCredentials"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	if user := a.loginUser(c); user != nil {
		if err := a.clientService.ValidateClientTrafficForAdmin(user, req.Client.TotalGB); err != nil {
			jsonMsg(c, err.Error(), err)
			return
		}
	}
	if err := a.unifiedService.UpdateModuleOnlyClient(
		email, req.Client.TotalGB, req.Client.ExpiryTime, req.Client.LimitIP, req.Client.Enable,
		req.VpnInboundIds, req.VpnCredentials, view.OwnerId,
	); err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	notifyClientsChanged()
	jsonMsgObj(c, I18nWeb(c, "pages.inbounds.toasts.inboundClientUpdateSuccess"), pendingNodeObj(a.clientService.HasPendingNode(&a.inboundService, email)), nil)
}

func (a *ClientController) delete(c *gin.Context) {
	email := c.Param("email")
	if _, recErr := a.clientService.GetRecordByEmail(nil, email); recErr != nil {
		// No Xray record: deleting a module-only identity removes its
		// module rows through the cascade path.
		if !a.moduleOnlyScopeGate(c, email, "delete") {
			return
		}
		deleted, delErr := a.unifiedService.DeleteModuleIdentity(email)
		if delErr != nil {
			jsonMsg(c, I18nWeb(c, "somethingWentWrong"), delErr)
			return
		}
		if !deleted {
			jsonMsg(c, I18nWeb(c, "get"), errors.New("client not found or not permitted"))
			return
		}
		notifyClientsChanged()
		jsonMsg(c, I18nWeb(c, "pages.inbounds.toasts.inboundClientDeleteSuccess"), nil)
		return
	}
	rec, ok := a.requireClientInScope(c, email, "delete")
	if !ok {
		return
	}
	keepTraffic := c.Query("keepTraffic") == "1"
	needRestart, err := a.clientService.DeleteByEmail(&a.inboundService, email, keepTraffic)
	// Flagged before the error check: a partly-applied delete already removed
	// the client from the inbounds that succeeded, and those need the restart.
	if needRestart {
		a.xrayService.SetToNeedRestart()
	}
	if err != nil {
		// A partly-applied call committed real removals; a rejected one
		// touched nothing, and broadcasting those would refetch every
		// panel for nothing. The record survives a failed delete, so its
		// VPN module rows stay attached to it — no cascade here.
		if needRestart {
			notifyClientsChanged()
		}
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	notifyClientsChanged()
	// Cascade: the client's VPN module rows share its subscription
	// identity and must not outlive the record — they keep entitlements
	// and daemon credentials and would fold back into a subscription if
	// the identity were reused. This replaces the old OpenVPN-only
	// cleanup hook, which matched by email alone, deleted the row
	// directly (no daemon-side cleanup) and discarded its result. The
	// record is already gone, so a cascade failure is a partial success
	// and is reported the way the create / edit VPN syncs report theirs.
	subId := ""
	if rec != nil {
		subId = rec.SubID
	}
	if vpnErr := a.unifiedService.DeleteClientVpnAttachments(subId, email); vpnErr != nil {
		jsonMsg(c, "client deleted, but removing the VPN attachments failed", vpnErr)
		return
	}
	jsonMsg(c, I18nWeb(c, "pages.inbounds.toasts.inboundClientDeleteSuccess"), nil)
}

type attachDetachBody struct {
	InboundIds []int `json:"inboundIds"`
}

type externalLinksBody struct {
	ExternalLinks []service.ExternalLinkInput `json:"externalLinks"`
}

func (a *ClientController) attach(c *gin.Context) {
	email := c.Param("email")
	if _, ok := a.requireClientInScope(c, email, "update"); !ok {
		return
	}
	var body attachDetachBody
	if err := c.ShouldBindJSON(&body); err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	if !a.requireInboundsInScope(c, "update", body.InboundIds) {
		return
	}
	needRestart, err := a.clientService.AttachByEmail(&a.inboundService, email, body.InboundIds)
	if needRestart {
		a.xrayService.SetToNeedRestart()
	}
	// A partly-applied call committed real clients; a rejected one touched
	// nothing, and broadcasting those would refetch every panel for nothing.
	if needRestart || err == nil {
		notifyClientsChanged()
	}
	if err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	jsonMsgObj(c, I18nWeb(c, "pages.inbounds.toasts.inboundClientAddSuccess"), pendingNodeObj(a.inboundService.AnyNodePending(body.InboundIds)), nil)
}

func (a *ClientController) setExternalLinks(c *gin.Context) {
	email := c.Param("email")
	if _, ok := a.requireClientInScope(c, email, "update"); !ok {
		return
	}
	var body externalLinksBody
	if err := c.ShouldBindJSON(&body); err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	if err := a.clientService.SetExternalLinksByEmail(email, body.ExternalLinks); err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	jsonMsg(c, I18nWeb(c, "pages.inbounds.toasts.inboundClientUpdateSuccess"), nil)
	notifyClientsChanged()
}

func (a *ClientController) resetAllTraffics(c *gin.Context) {
	if !a.requireGlobalClientScope(c, "reset_usage") {
		return
	}
	needRestart, err := a.clientService.ResetAllTraffics()
	if err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	jsonMsg(c, I18nWeb(c, "pages.inbounds.toasts.resetAllClientTrafficSuccess"), nil)
	if needRestart {
		a.xrayService.SetToNeedRestart()
	}
	notifyClientsChanged()
}

type bulkAdjustRequest struct {
	Emails        []string `json:"emails"`
	All           bool     `json:"all"`
	SkipUnlimited bool     `json:"skipUnlimited"`
	AddDays       int      `json:"addDays"`
	AddBytes      int64    `json:"addBytes"`
	Flow          string   `json:"flow"`
	LimitHwid     *int     `json:"limitHwid"`
	AdTag         string   `json:"adTag"`
}

func (a *ClientController) bulkAdjust(c *gin.Context) {
	var req bulkAdjustRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	user := a.loginUser(c)
	if user != nil && req.AddBytes > 0 {
		if err := a.clientService.ValidateClientTrafficForAdmin(user, req.AddBytes); err != nil {
			jsonMsg(c, err.Error(), err)
			return
		}
	}
	if req.All {
		clients, err := a.clientService.ListForScope(a.clientScope(c, "update"))
		if err != nil {
			jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
			return
		}
		req.Emails = make([]string, 0, len(clients))
		for _, cl := range clients {
			if cl.Email != "" {
				req.Emails = append(req.Emails, cl.Email)
			}
		}
	} else {
		req.Emails = a.scopeEmails(c, req.Emails, "update")
	}
	result, needRestart, err := a.clientService.BulkAdjust(&a.inboundService, req.Emails, req.AddDays, req.AddBytes, req.Flow, req.LimitHwid, req.AdTag, req.SkipUnlimited)
	if err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	jsonObj(c, result, nil)
	if needRestart {
		a.xrayService.SetToNeedRestart()
	}
	notifyClientsChanged()
}

type bulkDeleteRequest struct {
	Emails      []string `json:"emails"`
	KeepTraffic bool     `json:"keepTraffic"`
}

type bulkAttachRequest struct {
	Emails     []string `json:"emails"`
	InboundIds []int    `json:"inboundIds"`
}

func (a *ClientController) bulkAttach(c *gin.Context) {
	var req bulkAttachRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	req.Emails = a.scopeEmails(c, req.Emails, "update")
	if !a.requireInboundsInScope(c, "update", req.InboundIds) {
		return
	}
	result, needRestart, err := a.clientService.BulkAttach(&a.inboundService, req.Emails, req.InboundIds)
	if err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	jsonObj(c, result, nil)
	if needRestart {
		a.xrayService.SetToNeedRestart()
	}
	notifyClientsChanged()
}

type bulkDetachRequest struct {
	Emails     []string `json:"emails"`
	InboundIds []int    `json:"inboundIds"`
}

func (a *ClientController) bulkDetach(c *gin.Context) {
	var req bulkDetachRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	req.Emails = a.scopeEmails(c, req.Emails, "update")
	if !a.requireInboundsInScope(c, "update", req.InboundIds) {
		return
	}
	result, needRestart, err := a.clientService.BulkDetach(&a.inboundService, req.Emails, req.InboundIds)
	if err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	jsonObj(c, result, nil)
	if needRestart {
		a.xrayService.SetToNeedRestart()
	}
	notifyClientsChanged()
}

func (a *ClientController) bulkDelete(c *gin.Context) {
	var req bulkDeleteRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	req.Emails = a.scopeEmails(c, req.Emails, "delete")
	result, needRestart, err := a.clientService.BulkDelete(&a.inboundService, req.Emails, req.KeepTraffic)
	if err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	// Module-only identities have no record for BulkDelete to find;
	// their "client not found" skips are real clients — delete their
	// module rows through the cascade path instead.
	if len(result.Skipped) > 0 {
		kept := result.Skipped[:0]
		for _, skip := range result.Skipped {
			if skip.Reason == "client not found" {
				if deleted, delErr := a.unifiedService.DeleteModuleIdentity(skip.Email); delErr == nil && deleted {
					result.Deleted++
					continue
				}
			}
			kept = append(kept, skip)
		}
		result.Skipped = kept
	}
	jsonObj(c, result, nil)
	if needRestart {
		a.xrayService.SetToNeedRestart()
	}
	notifyClientsChanged()
}

type bulkEnableRequest struct {
	Emails []string `json:"emails"`
}

func (a *ClientController) bulkEnable(c *gin.Context) {
	a.bulkSetEnable(c, true)
}

func (a *ClientController) bulkDisable(c *gin.Context) {
	a.bulkSetEnable(c, false)
}

func (a *ClientController) bulkSetEnable(c *gin.Context, enable bool) {
	var req bulkEnableRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	req.Emails = a.scopeEmails(c, req.Emails, "update")
	result, needRestart, err := a.clientService.BulkSetEnable(&a.inboundService, req.Emails, enable)
	if err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	// Module-only identities: flip their module rows (see bulkDelete).
	if len(result.Skipped) > 0 {
		kept := result.Skipped[:0]
		for _, skip := range result.Skipped {
			if skip.Reason == "client not found" {
				if changed, setErr := a.unifiedService.SetModuleIdentityEnable(skip.Email, enable); setErr == nil && changed > 0 {
					result.Changed++
					continue
				}
			}
			kept = append(kept, skip)
		}
		result.Skipped = kept
	}
	jsonObj(c, result, nil)
	if needRestart {
		a.xrayService.SetToNeedRestart()
	}
	notifyClientsChanged()
}

func (a *ClientController) bulkCreate(c *gin.Context) {
	var payloads []service.ClientCreatePayload
	if err := c.ShouldBindJSON(&payloads); err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	user := a.loginUser(c)
	if user != nil {
		if err := a.clientService.ValidateClientCreationForAdmin(user, len(payloads)); err != nil {
			jsonMsg(c, err.Error(), err)
			return
		}
		for _, p := range payloads {
			if err := a.clientService.ValidateClientTrafficForAdmin(user, p.Client.TotalGB); err != nil {
				jsonMsg(c, err.Error(), err)
				return
			}
		}
	}
	for i := range payloads {
		if !a.requireInboundsInScope(c, "create", payloads[i].InboundIds) {
			return
		}
		if user != nil {
			forceCreateOwnership(user, &payloads[i].Client.OwnerAdminId)
		}
	}
	result, needRestart, err := a.clientService.BulkCreate(&a.inboundService, payloads)
	if err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	// Same ownership stamp as the single create: without it an "own"-scoped
	// admin would create clients it could not then see.
	a.stampOwnerForPayloads(c, payloads)
	jsonObj(c, result, nil)
	if needRestart {
		a.xrayService.SetToNeedRestart()
	}
	notifyClientsChanged()
}

func (a *ClientController) delDepleted(c *gin.Context) {
	if !a.requireGlobalClientScope(c, "delete") {
		return
	}
	deleted, needRestart, err := a.clientService.DelDepleted(&a.inboundService)
	if err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	jsonObj(c, gin.H{"deleted": deleted}, nil)
	if needRestart {
		a.xrayService.SetToNeedRestart()
	}
	notifyClientsChanged()
}

// export returns every client as a {client, inboundIds} list in the standard
// envelope. The frontend renders it in a read-only CodeMirror viewer (Copy /
// Download), so this hands back data rather than streaming a file attachment.
func (a *ClientController) export(c *gin.Context) {
	// Scoped: an export is a copy of the clients list, and handing out every row
	// would undo the scoping the list itself applies.
	items, err := a.clientService.ExportForScope(a.clientScope(c, "view"))
	if err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	jsonObj(c, items, nil)
}

type importClientsRequest struct {
	Data string `json:"data"`
}

// importClients accepts the pasted export text as a JSON body { "data": "..." },
// mirroring the inbound import flow. The data string is itself a JSON-encoded
// []ClientCreatePayload, so it is unmarshalled in a second step.
func (a *ClientController) importClients(c *gin.Context) {
	var req importClientsRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	var items []service.ClientCreatePayload
	if err := json.Unmarshal([]byte(req.Data), &items); err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	user := a.loginUser(c)
	if user != nil {
		if err := a.clientService.ValidateClientCreationForAdmin(user, len(items)); err != nil {
			jsonMsg(c, err.Error(), err)
			return
		}
		for _, it := range items {
			if err := a.clientService.ValidateClientTrafficForAdmin(user, it.Client.TotalGB); err != nil {
				jsonMsg(c, err.Error(), err)
				return
			}
		}
	}
	for i := range items {
		if !a.requireInboundsInScope(c, "create", items[i].InboundIds) {
			return
		}
		if user != nil {
			forceCreateOwnership(user, &items[i].Client.OwnerAdminId)
		}
	}
	result, needRestart, err := a.clientService.ImportClients(&a.inboundService, items)
	// Flagged before the error check: a failed traffic restore still leaves the
	// clients created before it committed, and those need the restart and refresh.
	if needRestart {
		a.xrayService.SetToNeedRestart()
	}
	if needRestart || result.Created > 0 || err == nil {
		notifyClientsChanged()
	}
	if err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	a.stampOwnerForPayloads(c, items)
	jsonObj(c, result, nil)
}

func (a *ClientController) delOrphans(c *gin.Context) {
	if !a.requireGlobalClientScope(c, "delete") {
		return
	}
	deleted, err := a.clientService.DeleteOrphans()
	if err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	jsonObj(c, gin.H{"deleted": deleted}, nil)
	notifyClientsChanged()
}

func (a *ClientController) resetTrafficByEmail(c *gin.Context) {
	email := c.Param("email")
	if _, recErr := a.clientService.GetRecordByEmail(nil, email); recErr != nil {
		// Module-only identity: zero the module rows' counters.
		if !a.moduleOnlyScopeGate(c, email, "reset_usage") {
			return
		}
		reset, resetErr := a.unifiedService.ResetModuleIdentityTraffic(email)
		if resetErr != nil {
			jsonMsg(c, I18nWeb(c, "somethingWentWrong"), resetErr)
			return
		}
		if !reset {
			jsonMsg(c, I18nWeb(c, "get"), errors.New("client not found or not permitted"))
			return
		}
		notifyClientsChanged()
		jsonMsg(c, I18nWeb(c, "pages.inbounds.toasts.resetInboundClientTrafficSuccess"), nil)
		return
	}
	if _, ok := a.requireClientInScope(c, email, "reset_usage"); !ok {
		return
	}
	needRestart, err := a.clientService.ResetTrafficByEmail(&a.inboundService, email)
	if err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	jsonMsg(c, I18nWeb(c, "pages.inbounds.toasts.resetInboundClientTrafficSuccess"), nil)
	if needRestart {
		a.xrayService.SetToNeedRestart()
	}
	notifyClientsChanged()
}

type trafficUpdateRequest struct {
	Upload   int64 `json:"upload"`
	Download int64 `json:"download"`
}

func (a *ClientController) updateTrafficByEmail(c *gin.Context) {
	email := c.Param("email")
	if _, ok := a.requireClientInScope(c, email, "update"); !ok {
		return
	}
	var req trafficUpdateRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	if err := a.inboundService.UpdateClientTrafficByEmail(email, req.Upload, req.Download); err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	jsonMsg(c, I18nWeb(c, "pages.inbounds.toasts.inboundClientUpdateSuccess"), nil)
	notifyClientsChanged()
}

func (a *ClientController) getIps(c *gin.Context) {
	email := c.Param("email")
	if _, ok := a.requireClientInScope(c, email, "view"); !ok {
		return
	}
	infos, err := a.inboundService.GetClientIpsWithNodes(email)
	jsonObj(c, infos, err)
}

func (a *ClientController) clientIpsByGuid(c *gin.Context) {
	data, err := a.inboundService.GetClientIpsByGuid()
	if err != nil {
		jsonObj(c, data, err)
		return
	}
	scope := a.clientScope(c, "view")
	if !service.ScopeRestrictsClients(scope) {
		jsonObj(c, data, nil)
		return
	}
	// This is node GUID -> client email -> IPs, not client UUID -> IPs.
	emails := make([]string, 0)
	for _, perEmail := range data {
		for email := range perEmail {
			emails = append(emails, email)
		}
	}
	allowed := scopedEmailSet(scope, emails)
	filtered := make(map[string]map[string][]model.ClientIpEntry)
	for guid, perEmail := range data {
		for email, ips := range perEmail {
			if _, ok := allowed[email]; ok {
				if filtered[guid] == nil {
					filtered[guid] = make(map[string][]model.ClientIpEntry)
				}
				filtered[guid][email] = ips
			}
		}
	}
	jsonObj(c, filtered, nil)
}

func (a *ClientController) clearIps(c *gin.Context) {
	email := c.Param("email")
	if _, ok := a.requireClientInScope(c, email, "update"); !ok {
		return
	}
	if err := a.inboundService.ClearClientIps(email); err != nil {
		jsonMsg(c, I18nWeb(c, "pages.inbounds.toasts.updateSuccess"), err)
		return
	}
	jsonMsg(c, I18nWeb(c, "pages.inbounds.toasts.logCleanSuccess"), nil)
}

func (a *ClientController) getHwids(c *gin.Context) {
	email := c.Param("email")
	if _, ok := a.requireClientInScope(c, email, "view"); !ok {
		return
	}
	infos, err := a.clientService.ListClientHwids(c.Param("email"))
	jsonObj(c, infos, err)
}

func (a *ClientController) clearHwids(c *gin.Context) {
	email := c.Param("email")
	if _, ok := a.requireClientInScope(c, email, "update"); !ok {
		return
	}
	if err := a.clientService.ClearClientHwids(c.Param("email")); err != nil {
		jsonMsg(c, I18nWeb(c, "pages.inbounds.toasts.updateSuccess"), err)
		return
	}
	jsonMsg(c, I18nWeb(c, "pages.inbounds.toasts.logCleanSuccess"), nil)
}

func (a *ClientController) deleteHwid(c *gin.Context) {
	if _, ok := a.requireClientInScope(c, c.Param("email"), "update"); !ok {
		return
	}
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	if err := a.clientService.DeleteClientHwid(c.Param("email"), id); err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	jsonMsg(c, I18nWeb(c, "pages.clients.hwidDeleted"), nil)
}

func (a *ClientController) onlines(c *gin.Context) {
	// The online list is a list of client emails, so it is scoped like every other
	// list of client emails.
	scope := a.clientScope(c, "view")
	// Xray-connected clients plus module identities with a live VPN
	// session (OpenVPN / IPsec / OpenConnect), resolved to the same row keys the
	// clients list renders — a folded identity's record email, a
	// module-only identity's module key.
	online := a.inboundService.GetOnlineClients()
	online = append(online, service.ModuleOnlineRowKeys()...)
	jsonObj(c, service.FilterClientEmailsForScope(scope, online), nil)
}

func (a *ClientController) onlinesByGuid(c *gin.Context) {
	// The keys are panel GUIDs, not client UUIDs; each value is a list of
	// emails and needs the same client scope as the flat online endpoint.
	scope := a.clientScope(c, "view")
	data := a.inboundService.GetOnlineClientsByGuid()
	if !service.ScopeRestrictsClients(scope) {
		jsonObj(c, data, nil)
		return
	}
	filtered := make(map[string][]string, len(data))
	for guid, emails := range data {
		if allowed := service.FilterClientEmailsForScope(scope, emails); len(allowed) > 0 {
			filtered[guid] = allowed
		}
	}
	jsonObj(c, filtered, nil)
}

// scopedEmailSet uses the same ownership, group and inbound restrictions as the
// clients list. Batch the lookup to stay below database bind-variable limits.
func scopedEmailSet(scope service.ClientAccessScope, emails []string) map[string]struct{} {
	allowed := make(map[string]struct{})
	seen := make(map[string]struct{}, len(emails))
	unique := make([]string, 0, len(emails))
	for _, email := range emails {
		if email == "" {
			continue
		}
		if _, ok := seen[email]; !ok {
			seen[email] = struct{}{}
			unique = append(unique, email)
		}
	}
	const batchSize = 400
	for start := 0; start < len(unique); start += batchSize {
		end := min(start+batchSize, len(unique))
		for _, email := range service.FilterClientEmailsForScope(scope, unique[start:end]) {
			allowed[email] = struct{}{}
		}
	}
	return allowed
}

// scopedActiveInbounds filters node GUID -> inbound tags. Activity is aggregate
// per inbound, not per client: expose tags only for inbounds linked to a visible
// client, and only on the physical node identified by that inbound. Keep an
// empty list for a known node with no visible active tags: a missing node means
// "do not gate" to the status UI, while an empty list means "gate all".
func (a *ClientController) scopedActiveInbounds(scope service.ClientAccessScope, data map[string][]string) (map[string][]string, error) {
	out := make(map[string][]string)
	if len(data) == 0 {
		return out, nil
	}
	db := database.GetDB()
	if db == nil {
		return nil, errors.New("database is not initialized")
	}
	var inbounds []model.Inbound
	if err := db.Select("id", "tag", "node_id", "origin_node_guid").Find(&inbounds).Error; err != nil {
		return nil, err
	}
	localGUID, err := a.settingService.GetPanelGuid()
	if err != nil {
		return nil, err
	}
	type inboundIdentity struct{ guid, tag string }
	byID := make(map[int]inboundIdentity)
	ids := make([]int, 0)
	for _, ib := range inbounds {
		if !service.ClientInboundsAllowedForScope(scope, []int{ib.Id}) {
			continue
		}
		guid := ib.OriginNodeGuid
		if guid == "" {
			if ib.NodeID == nil {
				guid = localGUID
			} else {
				guid = "node:" + strconv.Itoa(*ib.NodeID)
			}
		}
		if _, present := data[guid]; guid != "" && present {
			byID[ib.Id] = inboundIdentity{guid: guid, tag: ib.Tag}
			ids = append(ids, ib.Id)
		}
	}
	type clientLink struct {
		InboundID int
		Email     string
	}
	links := make([]clientLink, 0)
	const batchSize = 400
	for start := 0; start < len(ids); start += batchSize {
		end := min(start+batchSize, len(ids))
		var batch []clientLink
		if err := db.Table("client_inbounds").Select("client_inbounds.inbound_id, clients.email").
			Joins("JOIN clients ON clients.id = client_inbounds.client_id").
			Where("client_inbounds.inbound_id IN ?", ids[start:end]).Scan(&batch).Error; err != nil {
			return nil, err
		}
		links = append(links, batch...)
	}
	emails := make([]string, 0, len(links))
	for _, link := range links {
		emails = append(emails, link.Email)
	}
	allowed := scopedEmailSet(scope, emails)
	visibleTags := make(map[string]map[string]struct{})
	for _, link := range links {
		if _, ok := allowed[link.Email]; !ok {
			continue
		}
		ib := byID[link.InboundID]
		if visibleTags[ib.guid] == nil {
			visibleTags[ib.guid] = make(map[string]struct{})
			out[ib.guid] = []string{}
		}
		visibleTags[ib.guid][ib.tag] = struct{}{}
	}
	for guid, tags := range data {
		for _, tag := range tags {
			if _, ok := visibleTags[guid][tag]; ok {
				out[guid] = append(out[guid], tag)
			}
		}
	}
	return out, nil
}

func (a *ClientController) activeInbounds(c *gin.Context) {
	data := a.inboundService.GetActiveInboundsByGuid()
	scope := a.clientScope(c, "view")
	if !service.ScopeRestrictsClients(scope) {
		jsonObj(c, data, nil)
		return
	}
	filtered, err := a.scopedActiveInbounds(scope, data)
	jsonObj(c, filtered, err)
}

func (a *ClientController) lastOnline(c *gin.Context) {
	data, err := a.inboundService.GetClientsLastOnline()
	if err != nil {
		jsonObj(c, data, err)
		return
	}
	// Keyed by client email, so a scoped caller must not receive entries for
	// clients their role hides. The keys are narrowed with the same filter the
	// online list uses.
	scope := a.clientScope(c, "view")
	emails := make([]string, 0, len(data))
	for email := range data {
		emails = append(emails, email)
	}
	allowed := make(map[string]struct{}, len(emails))
	for _, email := range service.FilterClientEmailsForScope(scope, emails) {
		allowed[email] = struct{}{}
	}
	out := make(map[string]int64, len(allowed))
	for email, ts := range data {
		if _, ok := allowed[email]; ok {
			out[email] = ts
		}
	}
	jsonObj(c, out, nil)
}

func (a *ClientController) getTrafficByEmail(c *gin.Context) {
	email := c.Param("email")
	if _, ok := a.requireClientInScope(c, email, "view"); !ok {
		return
	}
	traffic, err := a.inboundService.GetClientTrafficByEmail(email)
	if err != nil {
		jsonMsg(c, I18nWeb(c, "pages.inbounds.toasts.trafficGetError"), err)
		return
	}
	jsonObj(c, traffic, nil)
}

func (a *ClientController) getSubLinks(c *gin.Context) {
	// The sub id is an opaque token that addresses a client without an email, so
	// it needs the same scope check every email-addressed read performs.
	if _, ok := a.requireClientInScopeBySubID(c, c.Param("subId"), "view"); !ok {
		return
	}
	links, err := a.inboundService.GetSubLinks(resolveHost(c), c.Param("subId"))
	if err != nil {
		jsonMsg(c, I18nWeb(c, "pages.inbounds.toasts.obtain"), err)
		return
	}
	jsonObj(c, links, nil)
}

func (a *ClientController) getSubUrl(c *gin.Context) {
	subId := c.Param("subId")
	if _, ok := a.requireClientInScopeBySubID(c, subId, "view"); !ok {
		return
	}
	subUrl := a.settingService.BuildFullSubURL(resolveHost(c), subId)
	jsonObj(c, gin.H{
		"subId":  subId,
		"subUrl": subUrl,
	}, nil)
}

func (a *ClientController) revokeSub(c *gin.Context) {
	email := c.Param("email")
	if _, ok := a.requireClientInScope(c, email, "update"); !ok {
		return
	}
	newSubId, needRestart, err := a.clientService.RevokeSubID(&a.inboundService, email)
	if needRestart {
		a.xrayService.SetToNeedRestart()
	}
	if needRestart || err == nil {
		notifyClientsChanged()
	}
	if err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	subUrl := a.settingService.BuildFullSubURL(resolveHost(c), newSubId)
	jsonObj(c, gin.H{
		"email":  email,
		"subId":  newSubId,
		"subUrl": subUrl,
	}, nil)
}

func (a *ClientController) getClientLinks(c *gin.Context) {
	email := c.Param("email")
	if _, ok := a.requireClientInScope(c, email, "view"); !ok {
		return
	}
	links, err := a.inboundService.GetAllClientLinks(resolveHost(c), c.Param("email"))
	if err != nil {
		jsonMsg(c, I18nWeb(c, "pages.inbounds.toasts.obtain"), err)
		return
	}
	jsonObj(c, links, nil)
}

func (a *ClientController) generateHappLink(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	clientID, err := strconv.Atoi(c.Param("id"))
	if err != nil || clientID < 1 {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), service.ErrHappLinkUnavailable)
		return
	}
	// A numeric client id is the easiest thing on the panel to enumerate, so this
	// route has to check the scope like the email-addressed ones do.
	if _, ok := a.requireClientInScopeByID(c, clientID, "view"); !ok {
		return
	}
	result, err := a.happGenerator.Generate(c.Request.Context(), clientID, c.Request.Host)
	if err != nil {
		if errors.Is(err, service.ErrHappSourceTooLong) {
			// Keep the code exact so clients can localize it without exposing internal error details.
			c.JSON(http.StatusOK, entity.Msg{Success: false, Msg: "happ_source_too_long", Obj: nil})
			return
		}
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), service.ErrHappLinkUnavailable)
		return
	}
	jsonObj(c, result, nil)
}

func (a *ClientController) detach(c *gin.Context) {
	email := c.Param("email")
	if _, ok := a.requireClientInScope(c, email, "update"); !ok {
		return
	}
	var body attachDetachBody
	if err := c.ShouldBindJSON(&body); err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	if !a.requireInboundsInScope(c, "update", body.InboundIds) {
		return
	}
	needRestart, err := a.clientService.DetachByEmailMany(&a.inboundService, email, body.InboundIds)
	// Flagged before the error check: a partly-applied detach already removed
	// the client from the inbounds that succeeded, and those need the restart.
	if needRestart {
		a.xrayService.SetToNeedRestart()
	}
	// A partly-applied call committed real removals; a rejected one touched
	// nothing, and broadcasting those would refetch every panel for nothing.
	if needRestart || err == nil {
		notifyClientsChanged()
	}
	if err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	jsonMsgObj(c, I18nWeb(c, "pages.inbounds.toasts.inboundClientDeleteSuccess"), pendingNodeObj(a.inboundService.AnyNodePending(body.InboundIds)), nil)
}

type bulkResetRequest struct {
	Emails []string `json:"emails"`
}

func (a *ClientController) bulkResetTraffic(c *gin.Context) {
	var req bulkResetRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	req.Emails = a.scopeEmails(c, req.Emails, "reset_usage")
	affected, err := a.clientService.BulkResetTraffic(&a.inboundService, req.Emails)
	if err != nil {
		jsonMsg(c, I18nWeb(c, "somethingWentWrong"), err)
		return
	}
	// Module-only identities have no Xray traffic rows for
	// BulkResetTraffic to zero; reset their module rows instead,
	// mirroring the single resetTrafficByEmail fallback (and the
	// bulkDelete / bulkSetEnable module fallbacks above).
	for _, email := range req.Emails {
		if _, recErr := a.clientService.GetRecordByEmail(nil, email); recErr == nil {
			continue
		}
		if reset, resetErr := a.unifiedService.ResetModuleIdentityTraffic(email); resetErr == nil && reset {
			affected++
		}
	}
	jsonObj(c, gin.H{"affected": affected}, nil)
	a.xrayService.SetToNeedRestart()
	notifyClientsChanged()
}
