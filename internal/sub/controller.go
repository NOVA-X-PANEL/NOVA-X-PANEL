package sub

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/gin-gonic/gin"

	"github.com/mhsanaei/3x-ui/v3/internal/database"
	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
	"github.com/mhsanaei/3x-ui/v3/internal/logger"
	"github.com/mhsanaei/3x-ui/v3/internal/web/service"
	"github.com/mhsanaei/3x-ui/v3/internal/xray"
)

const (
	subMihomoPath      = "/mihomo/"
	subClashLegacyPath = "/clash-legacy/"
)

// writeSubError translates a service-layer result into an HTTP response.
// A nil error with no rows means the subId doesn't match anything (deleted
// client, never-existed id) and becomes 404. A real error becomes 500. No
// body — VPN clients only look at the status.
func writeSubError(c *gin.Context, err error) {
	if err == nil {
		c.Status(http.StatusNotFound)
		return
	}
	c.Status(http.StatusInternalServerError)
}

// cachedSubTemplate holds a parsed custom subscription template together with
// the modification time of the file it was parsed from, so the cache can be
// invalidated when an admin edits the template on disk.
type cachedSubTemplate struct {
	tmpl    *template.Template
	modTime time.Time
}

// SUBController handles HTTP requests for subscription links and JSON configurations.
type SUBController struct {
	subTitle            string
	subSupportUrl       string
	subProfileMode      string
	subProfileUrl       string
	subAnnounce         string
	subEnableRouting    bool
	subRoutingRules     string
	subJsonRoutingRules string
	subHideSettings     bool
	happConfig          HappConfig
	incyConfig          IncyConfig

	subIncyEnableRouting bool
	subIncyRoutingRules  string

	subPath            string
	subJsonPath        string
	subClashPath       string
	subClashAutoDetect bool
	clashUserAgent     *regexp.Regexp
	jsonAutoDetect     bool
	jsonUserAgent      *regexp.Regexp
	jsonAlwaysArray    bool
	jsonEnabled        bool
	clashEnabled       bool
	subEncrypt         bool
	updateInterval     string

	subService      *SubService
	subJsonService  *SubJsonService
	subClashService *SubClashService
	clientService   service.ClientService
	settingService  service.SettingService

	subTemplateMu    sync.RWMutex
	subTemplateCache map[string]*cachedSubTemplate

	releaseSettingsCache func()
}

type subControllerConfig struct {
	subPath      string
	subJsonPath  string
	subClashPath string

	subClashAutoDetect     bool
	subClashUserAgentRegex string
	subJsonAutoDetect      bool
	subJsonUserAgentRegex  string
	subJsonAlwaysArray     bool
	subJsonEnabled         bool
	subClashEnabled        bool

	subEncrypt     bool
	remarkTemplate string
	updateInterval string

	subJsonMux            string
	subJsonRules          string
	subJsonRoutingRules   string
	subJsonDns            string
	subJsonFinalMask      string
	subJsonObservatory    string
	subClashEnableRouting bool
	subClashRules         string
	subClashRemoteDNS     bool

	subTitle         string
	subSupportURL    string
	subProfileMode   string
	subProfileURL    string
	subAnnounce      string
	subEnableRouting bool
	subRoutingRules  string
	subHideSettings  bool
	happConfig       HappConfig
	incyConfig       IncyConfig

	subIncyEnableRouting bool
	subIncyRoutingRules  string
}

type SUBControllerOption func(*subControllerConfig)

func WithSUBPath(value string) SUBControllerOption {
	return func(config *subControllerConfig) { config.subPath = value }
}

func WithSUBJsonPath(value string) SUBControllerOption {
	return func(config *subControllerConfig) { config.subJsonPath = value }
}

func WithSUBClashPath(value string) SUBControllerOption {
	return func(config *subControllerConfig) { config.subClashPath = value }
}

func WithSUBClashAutoDetect(value bool) SUBControllerOption {
	return func(config *subControllerConfig) { config.subClashAutoDetect = value }
}

func WithSUBClashUserAgentRegex(value string) SUBControllerOption {
	return func(config *subControllerConfig) { config.subClashUserAgentRegex = value }
}

func WithSUBJsonAutoDetect(value bool) SUBControllerOption {
	return func(config *subControllerConfig) { config.subJsonAutoDetect = value }
}

func WithSUBJsonUserAgentRegex(value string) SUBControllerOption {
	return func(config *subControllerConfig) { config.subJsonUserAgentRegex = value }
}

func WithSUBJsonAlwaysArray(value bool) SUBControllerOption {
	return func(config *subControllerConfig) { config.subJsonAlwaysArray = value }
}

func WithSUBJsonEnabled(value bool) SUBControllerOption {
	return func(config *subControllerConfig) { config.subJsonEnabled = value }
}

func WithSUBClashEnabled(value bool) SUBControllerOption {
	return func(config *subControllerConfig) { config.subClashEnabled = value }
}

func WithSUBEncryption(value bool) SUBControllerOption {
	return func(config *subControllerConfig) { config.subEncrypt = value }
}

func WithSUBRemarkTemplate(value string) SUBControllerOption {
	return func(config *subControllerConfig) { config.remarkTemplate = value }
}

func WithSUBUpdateInterval(value string) SUBControllerOption {
	return func(config *subControllerConfig) { config.updateInterval = value }
}

func WithSUBJsonMux(value string) SUBControllerOption {
	return func(config *subControllerConfig) { config.subJsonMux = value }
}

func WithSUBJsonRules(value string) SUBControllerOption {
	return func(config *subControllerConfig) { config.subJsonRules = value }
}

func WithSUBJsonRoutingRules(value string) SUBControllerOption {
	return func(config *subControllerConfig) { config.subJsonRoutingRules = value }
}

func WithSUBJsonDns(value string) SUBControllerOption {
	return func(config *subControllerConfig) { config.subJsonDns = value }
}

func WithSUBJsonFinalMask(value string) SUBControllerOption {
	return func(config *subControllerConfig) { config.subJsonFinalMask = value }
}

func WithSUBJsonObservatory(value string) SUBControllerOption {
	return func(config *subControllerConfig) { config.subJsonObservatory = value }
}

func WithSUBClashEnableRouting(value bool) SUBControllerOption {
	return func(config *subControllerConfig) { config.subClashEnableRouting = value }
}

func WithSUBClashRules(value string) SUBControllerOption {
	return func(config *subControllerConfig) { config.subClashRules = value }
}

func WithSUBClashRemoteDNS(value bool) SUBControllerOption {
	return func(config *subControllerConfig) { config.subClashRemoteDNS = value }
}

func WithSUBTitle(value string) SUBControllerOption {
	return func(config *subControllerConfig) { config.subTitle = value }
}

func WithSUBSupportURL(value string) SUBControllerOption {
	return func(config *subControllerConfig) { config.subSupportURL = value }
}

func WithSUBProfileURL(value string) SUBControllerOption {
	return func(config *subControllerConfig) { config.subProfileURL = value }
}

func WithSUBProfileMode(value string) SUBControllerOption {
	return func(config *subControllerConfig) { config.subProfileMode = value }
}

func WithSUBAnnounce(value string) SUBControllerOption {
	return func(config *subControllerConfig) { config.subAnnounce = value }
}

func WithSUBEnableRouting(value bool) SUBControllerOption {
	return func(config *subControllerConfig) { config.subEnableRouting = value }
}

func WithSUBRoutingRules(value string) SUBControllerOption {
	return func(config *subControllerConfig) { config.subRoutingRules = value }
}

func WithSUBHideSettings(value bool) SUBControllerOption {
	return func(config *subControllerConfig) { config.subHideSettings = value }
}

func WithSUBIncyEnableRouting(value bool) SUBControllerOption {
	return func(config *subControllerConfig) { config.subIncyEnableRouting = value }
}

func WithSUBIncyRoutingRules(value string) SUBControllerOption {
	return func(config *subControllerConfig) { config.subIncyRoutingRules = value }
}

func WithSUBHappConfig(value HappConfig) SUBControllerOption {
	return func(config *subControllerConfig) { config.happConfig = value }
}

func WithSUBIncyConfig(value IncyConfig) SUBControllerOption {
	return func(config *subControllerConfig) { config.incyConfig = value }
}

func defaultSUBControllerConfig() subControllerConfig {
	return subControllerConfig{
		subPath:        "/sub/",
		subJsonPath:    "/json/",
		subClashPath:   "/clash/",
		subEncrypt:     true,
		remarkTemplate: service.DefaultRemarkTemplate,
		updateInterval: "12",
		subProfileMode: service.SubProfileModeNone,
	}
}

// Close unhooks the controller's settings cache from panel mutations.
func (a *SUBController) Close() {
	a.releaseSettingsCache()
}

// NewSUBController creates a new subscription controller with the given configuration.
func NewSUBController(g *gin.RouterGroup, options ...SUBControllerOption) *SUBController {
	config := defaultSUBControllerConfig()
	for _, option := range options {
		option(&config)
	}

	sub := NewSubService(config.remarkTemplate)
	releaseSettingsCache := sub.enableSettingsCache()
	subJsonSvc := NewSubJsonService(config.subJsonMux, config.subJsonRules, config.subJsonFinalMask, config.subJsonRoutingRules, sub)
	subJsonSvc.SetObservatoryConfig(config.subJsonObservatory)
	subJsonSvc.SetDnsConfig(config.subJsonDns)
	a := &SUBController{
		subTitle:            config.subTitle,
		subSupportUrl:       config.subSupportURL,
		subProfileMode:      config.subProfileMode,
		subProfileUrl:       config.subProfileURL,
		subAnnounce:         config.subAnnounce,
		subEnableRouting:    config.subEnableRouting,
		subRoutingRules:     config.subRoutingRules,
		subJsonRoutingRules: config.subJsonRoutingRules,
		subHideSettings:     config.subHideSettings,
		happConfig:          config.happConfig,
		incyConfig:          config.incyConfig,

		subIncyEnableRouting: config.subIncyEnableRouting,
		subIncyRoutingRules:  config.subIncyRoutingRules,

		subPath:            config.subPath,
		subJsonPath:        config.subJsonPath,
		subClashPath:       config.subClashPath,
		subClashAutoDetect: config.subClashAutoDetect,
		clashUserAgent:     compileUserAgentRegex("Clash/Mihomo", config.subClashUserAgentRegex, service.DefaultSubClashUserAgentRegex),
		jsonAutoDetect:     config.subJsonAutoDetect,
		jsonUserAgent:      compileUserAgentRegex("Xray JSON", config.subJsonUserAgentRegex, service.DefaultSubJsonUserAgentRegex),
		jsonAlwaysArray:    config.subJsonAlwaysArray,
		jsonEnabled:        config.subJsonEnabled,
		clashEnabled:       config.subClashEnabled,
		subEncrypt:         config.subEncrypt,
		updateInterval:     config.updateInterval,

		subService:      sub,
		subJsonService:  subJsonSvc,
		subClashService: NewSubClashService(config.subClashEnableRouting, config.subClashRules, config.subClashRemoteDNS, sub),

		subTemplateCache:     map[string]*cachedSubTemplate{},
		releaseSettingsCache: releaseSettingsCache,
	}
	a.initRouter(g)
	return a
}

// initRouter registers HTTP routes for subscription links and JSON endpoints
// on the provided router group.
func (a *SUBController) initRouter(g *gin.RouterGroup) {
	registerFormatRoutes := func(rg *gin.RouterGroup) {
		// Specific routes first (more specific than generic :subid)
		rg.GET(":subid/openvpn", a.subOpenVPN)
		rg.HEAD(":subid/openvpn", a.subOpenVPN)
		rg.GET(":subid/openvpn.ovpn", a.subOpenVPN)
		rg.HEAD(":subid/openvpn.ovpn", a.subOpenVPN)
		rg.GET(":subid/ovpn", a.subOpenVPN)
		rg.HEAD(":subid/ovpn", a.subOpenVPN)
		rg.GET(":subid/l2tp.mobileconfig", a.subL2TPMobileConfig)
		rg.HEAD(":subid/l2tp.mobileconfig", a.subL2TPMobileConfig)
		rg.GET(":subid/l2tp", a.subL2TPMobileConfig)
		rg.HEAD(":subid/l2tp", a.subL2TPMobileConfig)
		// Multi-inbound delivery: per-inbound OpenVPN profiles, the
		// all-in-one profile, the OpenConnect connect QR, and the IKEv2
		// artifacts. Legacy routes above keep serving the default inbound.
		rg.GET(":subid/ovpn/:inbound", a.subOpenVPNProfile)
		rg.HEAD(":subid/ovpn/:inbound", a.subOpenVPNProfile)
		rg.GET(":subid/openvpn-all.ovpn", a.subOpenVPNAllInOne)
		rg.HEAD(":subid/openvpn-all.ovpn", a.subOpenVPNAllInOne)
		rg.GET(":subid/openconnect-qr", a.subOpenConnectQR)
		rg.HEAD(":subid/openconnect-qr", a.subOpenConnectQR)
		rg.GET(":subid/ikev2.mobileconfig", a.subIKEv2MobileConfig)
		rg.HEAD(":subid/ikev2.mobileconfig", a.subIKEv2MobileConfig)
		rg.GET(":subid/ikev2.sswan", a.subIKEv2Sswan)
		rg.HEAD(":subid/ikev2.sswan", a.subIKEv2Sswan)
		rg.GET(":subid/ikev2.ps1", a.subIKEv2Script)
		rg.HEAD(":subid/ikev2.ps1", a.subIKEv2Script)
		rg.GET(":subid/l2tp.ps1", a.subL2TPScript)
		rg.HEAD(":subid/l2tp.ps1", a.subL2TPScript)
		rg.GET(":subid/hwid-status", a.hwidStatus)
		rg.HEAD(":subid/hwid-status", a.hwidStatus)
		rg.GET(":subid/clash", a.subClashs)
		rg.HEAD(":subid/clash", a.subClashs)
		rg.GET(":subid/singbox", a.subJsons)
		rg.HEAD(":subid/singbox", a.subJsons)
		rg.GET(":subid/xray", a.subJsons)
		rg.HEAD(":subid/xray", a.subJsons)
		rg.GET(":subid/json", a.subJsons)
		rg.HEAD(":subid/json", a.subJsons)
		rg.GET(":subid/plain", a.subPlain)
		rg.HEAD(":subid/plain", a.subPlain)
		rg.GET(":subid/info", a.subInfo)
		rg.HEAD(":subid/info", a.subInfo)
		rg.GET(":subid/page", a.subPage)
		rg.HEAD(":subid/page", a.subPage)
		// Generic :subid LAST - catches everything else
		rg.GET(":subid", a.subs)
		rg.HEAD(":subid", a.subs)
	}

	gLink := g.Group(a.subPath, setNoCacheHeaders)
	registerFormatRoutes(gLink)

	// Universal /sub/ route alias (Nexora-compatible master path)
	if !sameSubscriptionPath(a.subPath, "/sub/") &&
		(!a.jsonEnabled || !sameSubscriptionPath(a.subJsonPath, "/sub/")) &&
		(!a.clashEnabled || !sameSubscriptionPath(a.subClashPath, "/sub/")) {
		gSub := g.Group("/sub/", setNoCacheHeaders)
		registerFormatRoutes(gSub)
	}

	if a.jsonEnabled {
		gJson := g.Group(a.subJsonPath, setNoCacheHeaders)
		gJson.GET(":subid", a.subJsons)
		gJson.HEAD(":subid", a.subJsons)
	}
	if a.clashEnabled {
		gClash := g.Group(a.subClashPath, setNoCacheHeaders)
		gClash.GET(":subid", a.subClashs)
		gClash.HEAD(":subid", a.subClashs)
		if sameSubscriptionPath(a.subClashPath, subMihomoPath) {
			// The configured Clash path already provides the full Mihomo profile.
		} else if owner := a.configuredSubscriptionPathOwner(subMihomoPath); owner != "" {
			logger.Warningf("Mihomo subscription alias %q is unavailable because it conflicts with the configured %s path", subMihomoPath, owner)
		} else {
			gMihomo := g.Group(subMihomoPath, setNoCacheHeaders)
			gMihomo.GET(":subid", a.subClashs)
			gMihomo.HEAD(":subid", a.subClashs)
		}
		if owner := a.configuredSubscriptionPathOwner(subClashLegacyPath); owner != "" {
			logger.Warningf("Legacy Clash subscription alias %q is unavailable because it conflicts with the configured %s path", subClashLegacyPath, owner)
		} else {
			gLegacy := g.Group(subClashLegacyPath, setNoCacheHeaders)
			gLegacy.GET(":subid", a.subClashLegacy)
			gLegacy.HEAD(":subid", a.subClashLegacy)
		}
	}
}

func sameSubscriptionPath(left, right string) bool {
	return strings.Trim(left, "/") == strings.Trim(right, "/")
}

func (a *SUBController) configuredSubscriptionPathOwner(candidate string) string {
	if sameSubscriptionPath(candidate, a.subPath) {
		return "raw subscription"
	}
	if a.jsonEnabled && sameSubscriptionPath(candidate, a.subJsonPath) {
		return "JSON subscription"
	}
	if a.clashEnabled && sameSubscriptionPath(candidate, a.subClashPath) {
		return "Clash subscription"
	}
	return ""
}

// maybeServeSubPage renders the HTML info page when the request comes from a
// browser (Accept: text/html) or explicitly asks for it (?html=1 or ?view=html).
// It reports whether the request was handled. The remark template's per-client
// info is for the content a client app imports — the raw subscription body. A
// browser viewing the HTML info page gets clean, name-only remarks (usage is
// shown in the page summary).
func (a *SUBController) maybeServeSubPage(c *gin.Context) bool {
	accept := c.GetHeader("Accept")
	wantsHTML := strings.Contains(strings.ToLower(accept), "text/html") || c.Query("html") == "1" || strings.EqualFold(c.Query("view"), "html")
	if !wantsHTML {
		return false
	}
	page, ok := a.buildSubPageData(c)
	if !ok {
		return true
	}
	a.serveSubPage(c, page.BasePath, page)
	return true
}

func (a *SUBController) maybeServeSubInfo(c *gin.Context) bool {
	if !strings.EqualFold(c.Query("format"), "info") {
		return false
	}
	page, ok := a.buildSubPageData(c)
	if !ok {
		return true
	}
	info := a.subPageContext(page)
	delete(info, "links")
	info["emails"] = dedupeEmails(page.Emails)
	c.JSON(http.StatusOK, info)
	return true
}

func (a *SUBController) buildSubPageData(c *gin.Context) (PageData, bool) {
	subId := c.Param("subid")
	_, host, _, hostHeader := a.subService.ResolveRequest(c)
	subReq := a.subService.ForRequest(host)
	subReq.subscriptionBody = false
	subs, emails, lastOnline, traffic, err := subReq.getSubs(subId)

	var ovpnUser model.OpenVPNUser
	db := database.GetDB()
	// NOVA: Module-only identities (a VPN-module user and NO Xray clients)
	// keep the historical behaviour: the page shows the module profiles
	// instead of links. Combined identities (Xray clients AND module
	// users) fall through to the normal page — getSubs has already folded
	// the module usage into the traffic aggregate, and the page renders
	// per-protocol cards.
	moduleOnly := false
	// The OpenVPN module-only branch serves INBOUND-scope users only:
	// a module-scope user belongs to the legacy module section and
	// their id is unknown to the subscription surface (404 below),
	// exactly like the identity folding in resolveModuleIdentity.
	var ovpnCandidates []model.OpenVPNUser
	_ = db.Where("sub_id = ? OR name = ? OR email = ?", subId, subId, subId).Find(&ovpnCandidates).Error
	for i := range ovpnCandidates {
		if ovpnCandidates[i].EffectiveScope() == model.VpnScopeInbound {
			ovpnUser = ovpnCandidates[i]
			break
		}
	}
	if ovpnUser.Id == 0 {
		// Defect #4: a row linked to the identity only by its derived
		// module name matches none of the direct keys above; resolve
		// it through the shared identity fold so an OpenVPN-only
		// identity gets its traffic/plan from the row as well.
		if id := resolveModuleIdentity(subId, nil); id.ovpn != nil {
			ovpnUser = *id.ovpn
		}
	}
	if ovpnUser.Id > 0 && len(subs) == 0 {
		// Fold sibling modules (OpenConnect / L2TP) into the module totals.
		identity := resolveModuleIdentity(subId, []string{ovpnUser.Name, ovpnUser.Email})
		totalByte := ovpnUser.TotalGB * 1024 * 1024 * 1024
		up := ovpnUser.Up
		down := ovpnUser.Down
		expiry := ovpnUser.ExpiryTime
		foldSibling := func(sUp, sDown, sTotalGB, sExpiry int64) {
			up += sUp
			down += sDown
			if lim := sTotalGB * 1024 * 1024 * 1024; lim > totalByte {
				totalByte = lim
			}
			if sExpiry > 0 && (expiry == 0 || sExpiry < expiry) {
				expiry = sExpiry
			}
		}
		if identity.oc != nil {
			foldSibling(identity.oc.Up, identity.oc.Down, identity.oc.TotalGB, identity.oc.ExpiryTime)
		}
		if identity.l2tp != nil {
			foldSibling(identity.l2tp.Up, identity.l2tp.Down, identity.l2tp.TotalGB, identity.l2tp.ExpiryTime)
		}
		traffic = xray.ClientTraffic{
			Email:      ovpnUser.Name,
			Up:         up,
			Down:       down,
			Total:      totalByte,
			ExpiryTime: expiry,
			Enable:     ovpnUser.Enable,
		}
		emails = []string{ovpnUser.Name}
		subs = []string{}
		err = nil
		moduleOnly = true
	}
	if !moduleOnly && len(subs) == 0 {
		// H4: customers whose ONLY identity lives in the OpenConnect or
		// L2TP/IPsec module never matched the OpenVPN-only branch above
		// and fell through to a 404 despite having a complete page to
		// show (subPageContext renders their protocol blocks). Resolve
		// them the same way before treating the id as unknown.
		if mTraffic, mEmails, ok := moduleOnlyTraffic(subId); ok {
			traffic, emails = mTraffic, mEmails
			subs = []string{}
			err = nil
			moduleOnly = true
		}
	}
	if !moduleOnly {
		if err != nil {
			writeSubError(c, err)
			return PageData{}, false
		}
		if len(subs) == 0 {
			// A known client can legitimately have no active links when disabled or
			// expired. Keep its info page available, but never infer or expose links
			// from the underlying external-link records here.
			var knownClients int64
			if queryErr := db.Model(&model.ClientRecord{}).Where("sub_id = ?", subId).Count(&knownClients).Error; queryErr != nil {
				writeSubError(c, queryErr)
				return PageData{}, false
			}
			if knownClients == 0 {
				writeSubError(c, nil)
				return PageData{}, false
			}
		}
	}
	// fixed13 Class C: fold the headline status. BuildPageData (and,
	// through subPageContext, the /info top-level "enabled") takes its
	// status from the Xray traffic aggregate alone, but a VPN-only
	// identity attached to no Xray inbound has no client_traffics row,
	// so it reported Inactive while an entitled module row was enabled
	// and serving. The folded status is traffic-enabled OR any module
	// row of the identity enabled, resolved by the same identity fold
	// used for quota/expiry — only an identity disabled everywhere
	// stays Inactive. Per-kind blocks keep their own enable values.
	if !traffic.Enable {
		foldEmails := emails
		if len(foldEmails) == 0 {
			// getSubs yields no emails for an inbound-less identity;
			// fall back to its client records so module rows matched
			// by client email still resolve.
			var records []model.ClientRecord
			if err := db.Model(&model.ClientRecord{}).Where("sub_id = ?", subId).Find(&records).Error; err == nil {
				for _, r := range records {
					if r.Email != "" {
						foldEmails = append(foldEmails, r.Email)
					}
				}
			}
		}
		if resolveModuleIdentity(subId, foldEmails).anyEnabled() {
			traffic.Enable = true
		}
	}
	subURL, subJsonURL, subClashURL := subReq.BuildURLs(a.subPath, a.subJsonPath, a.subClashPath, subId)
	if !a.jsonEnabled {
		subJsonURL = ""
	}
	if !a.clashEnabled {
		subClashURL = ""
	}
	basePath, exists := c.Get("base_path")
	if !exists {
		basePath = "/"
	}
	basePathStr := basePath.(string)
	metadata := a.metadataForSubRequest(func() *SubService { return subReq }, subId, "")
	page := subReq.BuildPageData(subId, hostHeader, traffic, lastOnline, subs, emails, subURL, subJsonURL, subClashURL, basePathStr, metadata.Title, metadata.SupportURL)
	page.SubAnnounce = metadata.Announce
	return page, true
}

// moduleOnlyTraffic reports whether subId belongs to a customer whose
// only identity lives in the OpenConnect or L2TP/IPsec module — no
// OpenVPN user (that branch is handled by the caller) — and if so
// builds the page traffic aggregate for them, folding sibling module
// rows that share the primary row's name/email. It returns ok=false
// for unknown ids and for combined identities, so those keep their
// existing behaviour (404 / the regular page) exactly.
//
// A unified client ALWAYS has a ClientRecord, so the gate must not
// bail on the record's mere existence (D2): the record is what makes
// the identity unified, and its email is what the online set keys on,
// so it is included in the returned emails.
func moduleOnlyTraffic(subId string) (xray.ClientTraffic, []string, bool) {
	identity := resolveModuleIdentity(subId, nil)
	if identity.ovpn != nil || (identity.oc == nil && identity.l2tp == nil) {
		return xray.ClientTraffic{}, nil, false
	}
	primaryName, primaryEmail, enable := "", "", false
	if identity.oc != nil {
		primaryName, primaryEmail, enable = identity.oc.Name, identity.oc.Email, identity.oc.Enable
	} else {
		primaryName, primaryEmail, enable = identity.l2tp.Name, identity.l2tp.Email, identity.l2tp.Enable
	}
	// Re-resolve with the primary row's aliases so sibling module rows
	// registered under the same name/email fold into the totals,
	// mirroring the OpenVPN module-only branch.
	full := resolveModuleIdentity(subId, []string{primaryName, primaryEmail})
	up, down, totalBytes, expiry := full.usage()
	if full.oc != nil && full.oc.Enable {
		enable = true
	}
	if full.l2tp != nil && full.l2tp.Enable {
		enable = true
	}
	// The online set keys the ClientRecord email (ModuleOnlineRowKeys
	// returns the record email when the identity matches a record), so
	// isOnline can only match when the record emails are in the list.
	emails := []string{primaryName}
	if db := database.GetDB(); db != nil {
		var recEmails []string
		_ = db.Model(&model.ClientRecord{}).Where("sub_id = ?", subId).Pluck("email", &recEmails).Error
		emails = append(emails, recEmails...)
	}
	return xray.ClientTraffic{
		Email:      primaryName,
		Up:         up,
		Down:       down,
		Total:      totalBytes,
		ExpiryTime: expiry,
		Enable:     enable,
	}, dedupeEmails(emails), true
}

func dedupeEmails(emails []string) []string {
	out := make([]string, 0, len(emails))
	seen := make(map[string]struct{}, len(emails))
	for _, email := range emails {
		if email == "" {
			continue
		}
		if _, dup := seen[email]; dup {
			continue
		}
		seen[email] = struct{}{}
		out = append(out, email)
	}
	return out
}

// subs handles HTTP requests for subscription links, returning either HTML page or base64-encoded subscription data.
func (a *SUBController) subs(c *gin.Context) {
	userAgent := c.GetHeader("User-Agent")
	format := strings.ToLower(strings.TrimSpace(c.Query("format")))
	switch format {
	case "info":
		a.subInfo(c)
		logSubscriptionRoute(userAgent, "info")
		return
	case "html", "page":
		a.subPage(c)
		logSubscriptionRoute(userAgent, "html")
		return
	case "clash", "meta", "mihomo":
		if !a.enforceHwid(c) {
			return
		}
		if a.serveClashBody(c, false, false) {
			a.recordSubscriptionFetch(c)
			logSubscriptionRoute(userAgent, "clash")
			return
		}
	case "singbox", "sing-box", "json", "xray":
		if !a.enforceHwid(c) {
			return
		}
		if a.serveJsonBody(c, true, "application/json; charset=utf-8", false) {
			a.recordSubscriptionFetch(c)
			logSubscriptionRoute(userAgent, "json")
			return
		}
	case "openvpn", "ovpn":
		a.subOpenVPN(c)
		logSubscriptionRoute(userAgent, "openvpn")
		return
	case "l2tp", "mobileconfig":
		a.subL2TPMobileConfig(c)
		logSubscriptionRoute(userAgent, "l2tp")
		return
	case "plain", "raw":
		if !a.enforceHwid(c) {
			return
		}
		a.serveRawSubs(c, false)
		logSubscriptionRoute(userAgent, "plain")
		return
	case "base64", "b64":
		if !a.enforceHwid(c) {
			return
		}
		a.serveRawSubs(c, true)
		logSubscriptionRoute(userAgent, "base64")
		return
	}

	if a.maybeServeSubInfo(c) {
		logSubscriptionRoute(userAgent, "info")
		return
	}
	if a.maybeServeSubPage(c) {
		logSubscriptionRoute(userAgent, "html")
		return
	}
	if !a.enforceHwid(c) {
		return
	}
	if shouldAutoServeClash(a.subClashAutoDetect, a.clashEnabled, false, userAgent, a.clashUserAgent) && a.serveClashBody(c, false, false) {
		a.recordSubscriptionFetch(c)
		logSubscriptionRoute(userAgent, "clash")
		return
	}
	if (shouldAutoServeJson(a.jsonAutoDetect, a.jsonEnabled, false, userAgent, a.jsonUserAgent) || (a.jsonEnabled && isSingboxUserAgent(userAgent))) && a.serveJsonBody(c, true, "application/json; charset=utf-8", false) {
		a.recordSubscriptionFetch(c)
		logSubscriptionRoute(userAgent, "json")
		return
	}
	logSubscriptionRoute(userAgent, "raw")
	a.serveRawSubs(c, a.subEncrypt)
}

var singboxUARegex = regexp.MustCompile(`(?i)(sing-box|singbox|hiddify|nekobox|nekoray)`)

func isSingboxUserAgent(userAgent string) bool {
	return singboxUARegex.MatchString(userAgent)
}

func (a *SUBController) subPlain(c *gin.Context) {
	if !a.enforceHwid(c) {
		return
	}
	a.serveRawSubs(c, false)
}

func (a *SUBController) subOpenVPN(c *gin.Context) {
	subId := c.Param("subid")
	var ovpnUser model.OpenVPNUser
	db := database.GetDB()

	// 1. Try finding OpenVPNUser by sub_id
	if err := db.Where("sub_id = ?", subId).First(&ovpnUser).Error; err != nil || ovpnUser.Id == 0 {
		// 2. Try by name or email
		if err := db.Where("name = ? OR email = ?", subId, subId).First(&ovpnUser).Error; err != nil || ovpnUser.Id == 0 {
			// 3. Try matching VLESS client emails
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
			// 4. Try matching ClientRecord by subId
			if ovpnUser.Id == 0 {
				var clientRec model.ClientRecord
				if db.Where("sub_id = ?", subId).First(&clientRec).Error == nil && clientRec.Email != "" {
					_ = db.Where("name = ? OR email = ?", clientRec.Email, clientRec.Email).First(&ovpnUser).Error
				}
			}
		}
	}

	if ovpnUser.Id == 0 {
		c.String(http.StatusNotFound, "OpenVPN profile not found for this subscription")
		return
	}

	if !ovpnUser.Enable {
		c.String(http.StatusForbidden, "OpenVPN account is disabled")
		return
	}

	ovpnService := service.NewOpenVPNService()
	// The headline download is the combined profile: one full profile
	// per entitled, enabled OpenVPN inbound of the user's own scope —
	// the same set /info lists as openvpn.profiles. (It used to render
	// the legacy settings-driven profile here, which always pointed at
	// the module endpoint regardless of the user's entitlements.)
	conf, err := ovpnService.BuildCombinedProfile(&ovpnUser)
	if errors.Is(err, service.ErrNoEntitledOpenVPNInbound) {
		c.String(http.StatusNotFound, "OpenVPN profile not found for this subscription")
		return
	}
	if err != nil {
		c.String(http.StatusInternalServerError, "failed to generate configuration: "+err.Error())
		return
	}

	setNoCacheHeaders(c)
	c.Header("Content-Type", "application/x-openvpn-profile")
	c.Header("Content-Disposition", fmt.Sprintf("attachment; filename=\"%s.ovpn\"", ovpnUser.Name))
	c.String(http.StatusOK, conf)
}

// subL2TPMobileConfig serves the per-user Apple .mobileconfig (L2TP
// profile) for a subscription identity — the L2TP sibling of subOpenVPN.
func (a *SUBController) subL2TPMobileConfig(c *gin.Context) {
	subId := c.Param("subid")
	db := database.GetDB()

	identity := resolveModuleIdentity(subId, nil)
	l2tpUser := identity.l2tp
	if l2tpUser == nil {
		// Fall back to the identity's Xray client emails / client record,
		// mirroring subOpenVPN's resolution chain.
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
			if db.Where("sub_id = ?", subId).First(&clientRec).Error == nil && clientRec.Email != "" {
				clientEmails = append(clientEmails, clientRec.Email)
			}
		}
		if len(clientEmails) > 0 {
			identity = resolveModuleIdentity(subId, clientEmails)
			l2tpUser = identity.l2tp
		}
	}

	if l2tpUser == nil {
		c.String(http.StatusNotFound, "L2TP profile not found for this subscription")
		return
	}
	if !l2tpUser.Enable {
		c.String(http.StatusForbidden, "L2TP account is disabled")
		return
	}

	conf, err := service.NewL2TPService().GenerateMobileConfig(l2tpUser)
	if err != nil {
		c.String(http.StatusInternalServerError, "failed to generate configuration: "+err.Error())
		return
	}

	setNoCacheHeaders(c)
	c.Header("Content-Type", "application/x-apple-aspen-config")
	c.Header("Content-Disposition", fmt.Sprintf("attachment; filename=\"%s.mobileconfig\"", l2tpUser.Name))
	c.String(http.StatusOK, conf)
}

func (a *SUBController) subInfo(c *gin.Context) {
	page, ok := a.buildSubPageData(c)
	if !ok {
		return
	}
	info := a.subPageContext(page)
	delete(info, "links")
	info["emails"] = dedupeEmails(page.Emails)
	setNoCacheHeaders(c)
	c.JSON(http.StatusOK, info)
}

func (a *SUBController) subPage(c *gin.Context) {
	page, ok := a.buildSubPageData(c)
	if !ok {
		return
	}
	a.serveSubPage(c, page.BasePath, page)
}

func (a *SUBController) serveRawSubs(c *gin.Context, encrypt bool) {
	userAgent := c.GetHeader("User-Agent")
	subId := c.Param("subid")
	scheme, host, hostWithPort, _ := a.subService.ResolveRequest(c)
	subReq := a.subService.ForRequest(host)
	subReq.subscriptionBody = true
	subs, _, _, traffic, err := subReq.getSubs(subId)
	if err != nil || subs == nil {
		writeSubError(c, err)
		return
	}

	var result strings.Builder
	for _, sub := range subs {
		result.WriteString(sub)
		result.WriteString("\n")
	}

	header := subReq.subscriptionUserinfo(traffic)
	metadata := a.metadataForSubRequest(func() *SubService { return subReq }, subId, builtinProfileURL(c, scheme, hostWithPort))
	a.ApplyCommonHeaders(c, header, a.updateInterval, metadata.Title, metadata.SupportURL, metadata.ProfileURL, metadata.Announce, a.subEnableRouting, a.subRoutingRules, a.subHideSettings)

	if IsIncyClient(userAgent) && a.subIncyEnableRouting && a.subIncyRoutingRules != "" {
		incyRules, _, err := resolveIncyRoutingSource(a.subIncyRoutingRules)
		if err == nil && strings.TrimSpace(incyRules) != "" {
			result.WriteString(incyRules)
			result.WriteString("\n")
			c.Writer.Header().Del("Routing")
		}
	}

	if encrypt {
		c.String(200, base64.StdEncoding.EncodeToString([]byte(result.String())))
	} else {
		c.String(200, result.String())
	}
	a.recordSubscriptionFetch(c)
}

func (a *SUBController) recordSubscriptionFetch(c *gin.Context) {
	if c.Request == nil || c.Request.Method != http.MethodGet || c.Writer.Status() != http.StatusOK {
		return
	}
	if err := a.subService.RecordSubscriptionFetch(c.Param("subid")); err != nil {
		logger.Warning("Failed to record subscription fetch:", err)
	}
}

func shouldAutoServeClash(autoDetect, clashEnabled, wantsHTML bool, userAgent string, userAgentRegex *regexp.Regexp) bool {
	return shouldAutoServeFormat(autoDetect, clashEnabled, wantsHTML, userAgent, userAgentRegex)
}

func shouldAutoServeJson(autoDetect, jsonEnabled, wantsHTML bool, userAgent string, userAgentRegex *regexp.Regexp) bool {
	return shouldAutoServeFormat(autoDetect, jsonEnabled, wantsHTML, userAgent, userAgentRegex)
}

func shouldAutoServeFormat(autoDetect, formatEnabled, wantsHTML bool, userAgent string, userAgentRegex *regexp.Regexp) bool {
	if !autoDetect || !formatEnabled || wantsHTML || userAgentRegex == nil {
		return false
	}
	return userAgentRegex.MatchString(userAgent)
}

func logSubscriptionRoute(userAgent, branch string) {
	logger.Debugf("Subscription request routed: branch=%s user_agent=%q", branch, sanitizeUserAgentForLog(userAgent))
}

func sanitizeUserAgentForLog(userAgent string) string {
	clean := strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, userAgent)
	runes := []rune(clean)
	if len(runes) > 512 {
		return string(runes[:512])
	}
	return clean
}

func compileUserAgentRegex(name, pattern, defaultPattern string) *regexp.Regexp {
	pattern = strings.TrimSpace(pattern)
	if pattern == "" {
		pattern = strings.TrimSpace(defaultPattern)
	}
	if pattern == "" {
		return nil
	}
	compiled, err := regexp.Compile(pattern)
	if err == nil {
		return compiled
	}
	logger.Warningf("Invalid %s User-Agent regex %q; falling back to default %q: %v", name, pattern, defaultPattern, err)
	if strings.TrimSpace(defaultPattern) == "" {
		return nil
	}
	return regexp.MustCompile(defaultPattern)
}

// serveSubPage renders internal/web/dist/subpage.html for the current subscription
// request. The Vite-built SPA reads window.__SUB_PAGE_DATA__ on mount —
// we inject that here, along with window.X_UI_BASE_PATH so the
// page's static asset references resolve correctly when the panel runs
// behind a URL prefix.
func (a *SUBController) serveSubPage(c *gin.Context, basePath string, page PageData) {
	var body []byte
	if diskBody, diskErr := os.ReadFile("internal/web/dist/subpage.html"); diskErr == nil {
		body = diskBody
	} else {
		readBody, err := fs.ReadFile(distFS, "dist/subpage.html")
		if err != nil {
			c.String(http.StatusInternalServerError, "missing embedded subpage")
			return
		}
		body = readBody
	}

	// Vite emits absolute asset URLs (`/assets/...`); when the panel is
	// installed under a custom URL prefix, rewrite them so the bundle
	// loads from `<basePath>assets/...` where the static handler is
	// actually mounted.
	if basePath != "/" && basePath != "" {
		body = bytes.ReplaceAll(body, []byte(`src="/assets/`), []byte(`src="`+basePath+`assets/`))
		body = bytes.ReplaceAll(body, []byte(`href="/assets/`), []byte(`href="`+basePath+`assets/`))
	}

	subData := a.subPageContext(page)

	// When an admin has configured a custom subscription theme, render it
	// instead of the default SPA. We render into a buffer first so a template
	// that fails mid-execution can't leave a partially-written (corrupt)
	// response — on any error we log and fall through to the default page.
	if themeDir, _ := a.settingService.GetSubThemeDir(); themeDir != "" {
		if tmpl, err := a.loadSubTemplate(themeDir); err != nil {
			logger.Error("sub: custom template parse failed, using default page:", err)
		} else if tmpl == nil {
			logger.Warning("sub: subThemeDir set but no usable template found, using default page:", themeDir)
		} else {
			var buf bytes.Buffer
			if execErr := tmpl.Execute(&buf, subData); execErr != nil {
				logger.Error("sub: custom template execution failed, using default page:", execErr)
			} else {
				c.Data(http.StatusOK, "text/html; charset=utf-8", buf.Bytes())
				return
			}
		}
	}

	subDataJSON, err := json.Marshal(subData)
	if err != nil {
		subDataJSON = []byte("{}")
	}

	// Defense-in-depth string-escape for the basePath embed — admin-
	// controlled but cheap to harden.
	jsEscape := strings.NewReplacer(
		`\`, `\\`,
		`"`, `\"`,
		"\n", `\n`,
		"\r", `\r`,
		"<", `<`,
		">", `>`,
		"&", `&`,
	)
	escapedBase := jsEscape.Replace(basePath)

	inject := []byte(`<script>window.X_UI_BASE_PATH="` + escapedBase + `";` +
		`window.__SUB_PAGE_DATA__=` + string(subDataJSON) + `;</script></head>`)
	out := bytes.Replace(body, []byte("</head>"), inject, 1)

	c.Data(http.StatusOK, "text/html; charset=utf-8", out)
}

// subPageContext builds the shared view-model map: the template context for
// custom sub themes, the window.__SUB_PAGE_DATA__ payload the SPA reads, and
// (without links) the ?format=info JSON body. The panel's "Calendar Type"
// setting decides whether dates render Gregorian or Jalali — surfaced here so
// consumers match the rest of the panel without a round-trip.
func (a *SUBController) subPageContext(page PageData) map[string]any {
	datepicker, _ := a.settingService.GetDatepicker()
	if datepicker == "" {
		datepicker = "gregorian"
	}
	subUpdates, _ := a.settingService.GetSubUpdates()
	updateHours, _ := strconv.Atoi(subUpdates)

	var ovpnUser model.OpenVPNUser
	db := database.GetDB()
	hasOvpn := false
	if db.Where("sub_id = ?", page.SId).First(&ovpnUser).Error == nil && ovpnUser.Id > 0 {
		hasOvpn = true
	} else if len(page.Emails) > 0 {
		if db.Where("name IN ? OR email IN ?", page.Emails, page.Emails).First(&ovpnUser).Error == nil && ovpnUser.Id > 0 {
			hasOvpn = true
		}
	} else if page.SId != "" {
		var clientRec model.ClientRecord
		if db.Where("sub_id = ?", page.SId).First(&clientRec).Error == nil && clientRec.Email != "" {
			if db.Where("name = ? OR email = ?", clientRec.Email, clientRec.Email).First(&ovpnUser).Error == nil && ovpnUser.Id > 0 {
				hasOvpn = true
			}
		}
	}
	if !hasOvpn {
		// Defect #4: a row linked to the identity only by its derived
		// module name (see resolveModuleIdentity) matches none of the
		// direct lookups above; resolve it through the shared identity
		// fold so the OpenVPN block renders for it too.
		if id := resolveModuleIdentity(page.SId, page.Emails); id.ovpn != nil {
			ovpnUser = *id.ovpn
			hasOvpn = true
		}
	}
	// The subscription page/info is a unified surface: only an
	// INBOUND-scope OpenVPN user appears on it. A module-scope user
	// keeps their own profile download endpoints but has no page here.
	if hasOvpn && ovpnUser.EffectiveScope() != model.VpnScopeInbound {
		hasOvpn = false
		ovpnUser = model.OpenVPNUser{}
	}
	var ovpnMap map[string]any
	var vpnMap map[string]any
	if hasOvpn && ovpnUser.Enable {
		downloadUrl := page.SubUrl
		if downloadUrl == "" {
			downloadUrl = "/sub/" + page.SId
		}
		if strings.HasSuffix(downloadUrl, "/openvpn") {
			downloadUrl = downloadUrl + ".ovpn"
		} else if !strings.HasSuffix(downloadUrl, "/openvpn.ovpn") {
			downloadUrl = strings.TrimSuffix(downloadUrl, "/") + "/openvpn.ovpn"
		}
		ovpnMap = map[string]any{
			"enabled":     true,
			"name":        ovpnUser.Name,
			"downloadUrl": downloadUrl,
		}
		vpnMap = map[string]any{
			"openvpn": map[string]any{
				"downloadUrl": downloadUrl,
			},
		}
		// Certificate-only users (fixed13) have no credentials to
		// show: the keys are omitted entirely rather than rendered
		// as empty username/password lines.
		if !ovpnUser.CertOnly {
			ovpnMap["password"] = ovpnUser.Password
			vpnMap["username"] = ovpnUser.Name
			vpnMap["password"] = ovpnUser.Password
		}
	}

	// NOVA: OpenConnect + L2TP delivery data and the combined plan block.
	// Identities without module rows get nil maps, exactly like OpenVPN.
	var ocMap map[string]any
	var l2tpMap map[string]any
	var planMap map[string]any
	identity := resolveModuleIdentity(page.SId, page.Emails)
	if identity.ovpn == nil && hasOvpn {
		identity.ovpn = &ovpnUser
	}
	if identity.any() {
		base := strings.TrimSuffix(page.SubUrl, "/")
		if base == "" {
			base = "/sub/" + page.SId
		}
		if vpnMap == nil {
			vpnMap = map[string]any{}
		}
		// Multi-inbound delivery data: per-inbound profile/server lists.
		// The legacy single-endpoint fields above stay untouched and keep
		// describing the DEFAULT inbound.
		inboundSvc := service.NewVpnInboundService()
		allInbounds, _ := inboundSvc.ListInboundsScoped("", model.VpnScopeInbound)
		if ovpnMap != nil && identity.ovpn != nil {
			entitled := service.EntitledInboundIds(identity.ovpn.InboundIds, model.VpnInboundKindOpenVPN, allInbounds)
			profiles := []map[string]any{}
			for _, ib := range allInbounds {
				if ib.Kind != model.VpnInboundKindOpenVPN || !ib.Enable || !model.InboundIdsContain(entitled, ib.Id) {
					continue
				}
				profiles = append(profiles, map[string]any{
					"name":        ib.Name,
					"remark":      ib.Remark,
					"inboundId":   ib.Id,
					"proto":       ib.Proto,
					"port":        ib.PublicRemotePort(),
					"downloadUrl": base + "/ovpn/" + ib.Name,
				})
			}
			ovpnMap["profiles"] = profiles
			if len(profiles) > 1 {
				ovpnMap["allInOneUrl"] = base + "/openvpn-all.ovpn"
			}
			if vm, ok := vpnMap["openvpn"].(map[string]any); ok {
				vm["profiles"] = profiles
				if len(profiles) > 1 {
					vm["allInOneUrl"] = base + "/openvpn-all.ovpn"
				}
			}
		}
		if identity.oc != nil && identity.oc.Enable {
			ocHost, ocPort, ocPin := service.OpenConnectSubEndpoint()
			ocMap = map[string]any{
				"enabled":  true,
				"name":     identity.oc.Name,
				"password": identity.oc.Password,
				"server":   ocHost,
				"port":     ocPort,
				"certPin":  ocPin,
				"url":      fmt.Sprintf("https://%s:%d", ocHost, ocPort),
			}
			vpnMap["openconnect"] = map[string]any{
				"server":   ocHost,
				"port":     ocPort,
				"username": identity.oc.Name,
				"password": identity.oc.Password,
				"certPin":  ocPin,
			}
			// Per-inbound server list (default included). Pins come from
			// the module status payload, which reads each inbound's cert.
			ocSvc := service.NewOpenConnectService()
			pinById := map[int]string{}
			if ocStatus, err := ocSvc.GetStatus(); err == nil && ocStatus != nil {
				for _, row := range ocStatus.Inbounds {
					pinById[row.Id] = row.CertPin
				}
			}
			entitled := service.EntitledInboundIds(identity.oc.InboundIds, model.VpnInboundKindOpenConnect, allInbounds)
			servers := []map[string]any{}
			for _, ib := range allInbounds {
				if ib.Kind != model.VpnInboundKindOpenConnect || !ib.Enable || !model.InboundIdsContain(entitled, ib.Id) {
					continue
				}
				ibCopy := ib
				host, portStr := ocSvc.ConnectHostPort(&ibCopy)
				portNum, _ := strconv.Atoi(portStr)
				servers = append(servers, map[string]any{
					"name":    ib.Name,
					"remark":  ib.Remark,
					"server":  host,
					"port":    portNum,
					"certPin": pinById[ib.Id],
					"url":     fmt.Sprintf("https://%s:%s", host, portStr),
					"qrUrl":   base + "/openconnect-qr?inbound=" + ib.Name,
				})
			}
			ocMap["servers"] = servers
			if vm, ok := vpnMap["openconnect"].(map[string]any); ok {
				vm["servers"] = servers
			}
		}
		if identity.l2tp != nil && identity.l2tp.Enable {
			l2tpHost, l2tpPSK := service.L2TPSubEndpoint()
			// fixed12: the legacy IKEv2 block resolves through the
			// IKEv2 inbound's own chain (Host override -> inbound
			// remoteHost -> module host), not the L2TP endpoint.
			ikev2Host, ikev2RemoteId := l2tpHost, l2tpHost
			for i := range allInbounds {
				if allInbounds[i].Kind == model.VpnInboundKindIKEv2 && allInbounds[i].IsDefault {
					ib := allInbounds[i]
					ikev2Host, ikev2RemoteId = service.NewL2TPService().IKEv2ServerFor(&ib)
					break
				}
			}
			mcUrl := base + "/l2tp.mobileconfig"
			l2tpMap = map[string]any{
				"enabled":         true,
				"name":            identity.l2tp.Name,
				"password":        identity.l2tp.Password,
				"server":          l2tpHost,
				"psk":             l2tpPSK,
				"mobileconfigUrl": mcUrl,
				"ikev2": map[string]any{
					"server":   ikev2Host,
					"username": identity.l2tp.Name,
					"password": identity.l2tp.Password,
					"remoteId": ikev2RemoteId,
				},
			}
			vpnMap["l2tp"] = map[string]any{
				"server":          l2tpHost,
				"username":        identity.l2tp.Name,
				"password":        identity.l2tp.Password,
				"psk":             l2tpPSK,
				"mobileconfigUrl": mcUrl,
			}
			// Per-inbound IKEv2 delivery: one artifact set per entitled
			// IKEv2 inbound, plus the L2TP Windows setup script.
			entitledIkev2 := service.EntitledInboundIds(identity.l2tp.InboundIds, model.VpnInboundKindIKEv2, allInbounds)
			ikev2Servers := []map[string]any{}
			for _, ib := range allInbounds {
				if ib.Kind != model.VpnInboundKindIKEv2 || !ib.Enable || !model.InboundIdsContain(entitledIkev2, ib.Id) {
					continue
				}
				server := ib.RemoteHost
				if server == "" {
					server = l2tpHost
				}
				remoteId := server
				// A Host attached to this inbound overrides the
				// advertised server; its SNI becomes the remoteId.
				if addr, _, sni, ok := service.VpnInboundHostOverride(&ib); ok {
					server = addr
					remoteId = addr
					if sni != "" {
						remoteId = sni
					}
				}
				ikev2Servers = append(ikev2Servers, map[string]any{
					"name":             ib.Name,
					"remark":           ib.Remark,
					"server":           server,
					"remoteId":         remoteId,
					"mobileconfigUrl":  base + "/ikev2.mobileconfig?inbound=" + ib.Name,
					"sswanUrl":         base + "/ikev2.sswan?inbound=" + ib.Name,
					"windowsScriptUrl": base + "/ikev2.ps1?inbound=" + ib.Name,
				})
			}
			l2tpMap["ikev2Servers"] = ikev2Servers
			l2tpMap["windowsScriptUrl"] = base + "/l2tp.ps1"
			if vm, ok := vpnMap["l2tp"].(map[string]any); ok {
				vm["ikev2Servers"] = ikev2Servers
				vm["windowsScriptUrl"] = base + "/l2tp.ps1"
			}
		}
		xrayAgg, _ := a.subService.AggregateTrafficByEmails(page.Emails)
		mUp, mDown, mLimit, mExpiry := identity.usage()
		planLimit := xrayAgg.Total
		if mLimit > planLimit {
			planLimit = mLimit
		}
		planExpiry := xrayAgg.ExpiryTime
		if mExpiry > 0 && (planExpiry == 0 || mExpiry < planExpiry) {
			planExpiry = mExpiry
		}
		planMap = map[string]any{
			"used":     xrayAgg.Up + xrayAgg.Down + mUp + mDown,
			"up":       xrayAgg.Up + mUp,
			"down":     xrayAgg.Down + mDown,
			"limit":    planLimit,
			"expiry":   planExpiry,
			"combined": true,
		}
	}

	return map[string]any{
		"sId":           page.SId,
		"enabled":       page.Enabled,
		"isOnline":      page.IsOnline,
		"download":      page.Download,
		"upload":        page.Upload,
		"total":         page.Total,
		"used":          page.Used,
		"remained":      page.Remained,
		"expire":        page.Expire,
		"lastOnline":    page.LastOnline,
		"downloadByte":  page.DownloadByte,
		"uploadByte":    page.UploadByte,
		"totalByte":     page.TotalByte,
		"subUrl":        page.SubUrl,
		"subJsonUrl":    page.SubJsonUrl,
		"subClashUrl":   page.SubClashUrl,
		"subTitle":      page.SubTitle,
		"subSupportUrl": page.SubSupportUrl,
		"subUpdates":    updateHours,
		"links":         page.Result,
		"emails":        page.Emails,
		"datepicker":    datepicker,
		"announce":      page.SubAnnounce,
		"openvpn":       ovpnMap,
		"openconnect":   ocMap,
		"l2tp":          l2tpMap,
		"plan":          planMap,
		"vpn":           vpnMap,
	}
}

func (a *SUBController) enforceHwid(c *gin.Context) bool {
	result, err := a.clientService.EnforceHwidForSubID(c.Param("subid"), service.HwidRequest{
		Hwid:        c.GetHeader("X-HWID"),
		UserAgent:   c.GetHeader("User-Agent"),
		DeviceOS:    c.GetHeader("X-Device-OS"),
		OsVersion:   c.GetHeader("X-Ver-OS"),
		DeviceModel: c.GetHeader("X-Device-Model"),
	})
	if err != nil {
		writeSubError(c, err)
		return false
	}
	applyHwidHeaders(c, result)
	if !result.Allowed {
		c.Status(http.StatusNotFound)
		return false
	}
	return true
}

func applyHwidHeaders(c *gin.Context, result service.HwidGateResult) {
	if result.Active {
		c.Header("X-Hwid-Active", "true")
	}
	if result.NotSupported {
		c.Header("X-Hwid-Not-Supported", "true")
	}
	if result.LimitReached {
		c.Header("X-Hwid-Limit", "true")
	}
	if result.MaxDevicesReached {
		c.Header("X-Hwid-Max-Devices-Reached", "true")
	}
}

// hwidStatus serves read-only device-slot counters for a subscription. It
// deliberately skips enforceHwid: asking about slots must not consume one.
func (a *SUBController) hwidStatus(c *gin.Context) {
	status, found, err := a.clientService.HwidSlotStatusForSubID(c.Param("subid"))
	if err != nil || !found {
		writeSubError(c, err)
		return
	}
	c.JSON(http.StatusOK, status)
}

// setNoCacheHeaders runs on every subscription route group: each one serves a per-subscriber body
// with live traffic, expiry and routing headers that no cache may keep.
func setNoCacheHeaders(c *gin.Context) {
	c.Header("Cache-Control", "no-cache, no-store, must-revalidate")
	c.Header("Pragma", "no-cache")
	c.Header("Expires", "0")
}

// loadSubTemplate returns the parsed custom subscription template located in
// themeDir, preferring sub.html over index.html. Parsed templates are cached and
// only re-parsed when the underlying file's modification time changes, so admin
// edits are picked up without paying a disk read + HTML parse on every request.
//
// It returns (nil, nil) when themeDir is not a usable directory or contains no
// template file — the caller should fall back to the default page. A non-nil
// error means a template file exists but failed to parse.
func (a *SUBController) loadSubTemplate(themeDir string) (*template.Template, error) {
	info, err := os.Stat(themeDir)
	if err != nil || !info.IsDir() {
		return nil, nil
	}

	templatePath := filepath.Join(themeDir, "index.html")
	if _, err := os.Stat(filepath.Join(themeDir, "sub.html")); err == nil {
		templatePath = filepath.Join(themeDir, "sub.html")
	}

	fi, err := os.Stat(templatePath)
	if err != nil {
		return nil, nil
	}
	modTime := fi.ModTime()

	a.subTemplateMu.RLock()
	cached := a.subTemplateCache[templatePath]
	a.subTemplateMu.RUnlock()
	if cached != nil && cached.modTime.Equal(modTime) {
		return cached.tmpl, nil
	}

	tmpl, err := template.ParseFiles(templatePath)
	if err != nil {
		return nil, err
	}

	a.subTemplateMu.Lock()
	a.subTemplateCache[templatePath] = &cachedSubTemplate{tmpl: tmpl, modTime: modTime}
	a.subTemplateMu.Unlock()
	return tmpl, nil
}

// subJsons handles HTTP requests for JSON subscription configurations. The
// device limit is enforced on every body route, ?view=raw included (#GHSA-7ww3).
func (a *SUBController) subJsons(c *gin.Context) {
	if strings.EqualFold(c.Query("view"), "raw") {
		if !a.enforceHwid(c) {
			return
		}
		if !a.serveJsonBody(c, a.jsonAlwaysArray, "application/json; charset=utf-8", true) {
			writeSubError(c, nil)
		}
		a.recordSubscriptionFetch(c)
		return
	}
	if a.maybeServeSubPage(c) {
		return
	}
	if !a.enforceHwid(c) {
		return
	}
	a.serveJson(c, a.jsonAlwaysArray, "text/plain; charset=utf-8")
}

func (a *SUBController) serveJson(c *gin.Context, alwaysReturnArray bool, contentType string) {
	if !a.serveJsonBody(c, alwaysReturnArray, contentType, false) {
		writeSubError(c, nil)
	}
	a.recordSubscriptionFetch(c)
}

func (a *SUBController) serveJsonBody(c *gin.Context, alwaysReturnArray bool, contentType string, rawDownload bool) bool {
	subId := c.Param("subid")
	scheme, host, hostWithPort, _ := a.subService.ResolveRequest(c)
	jsonSub, header, err := a.subJsonService.GetJson(subId, host, alwaysReturnArray)
	if err != nil {
		writeSubError(c, err)
		return true
	}
	if len(jsonSub) == 0 && header == "" {
		return false
	}
	var subReq *SubService
	metadata := a.metadataForSubRequest(func() *SubService {
		if subReq == nil {
			subReq = a.subService.ForRequest(host)
		}
		return subReq
	}, subId, builtinProfileURL(c, scheme, hostWithPort))
	a.ApplyCommonHeaders(c, header, a.updateInterval, metadata.Title, metadata.SupportURL, metadata.ProfileURL, metadata.Announce, a.subEnableRouting, a.subRoutingRules, a.subHideSettings)
	if rawDownload {
		c.Writer.Header().Set("Content-Disposition", `attachment; filename="subscription.json"`)
	}

	c.Data(200, contentType, []byte(jsonSub))
	return true
}

func (a *SUBController) subClashs(c *gin.Context) {
	a.subClash(c, false)
}

func (a *SUBController) subClashLegacy(c *gin.Context) {
	a.subClash(c, true)
}

func (a *SUBController) subClash(c *gin.Context, legacy bool) {
	if strings.EqualFold(c.Query("view"), "raw") {
		if !a.enforceHwid(c) {
			return
		}
		if !a.serveClashBody(c, true, legacy) {
			writeSubError(c, nil)
		}
		a.recordSubscriptionFetch(c)
		return
	}
	if a.maybeServeSubPage(c) {
		return
	}
	if !a.enforceHwid(c) {
		return
	}
	if !a.serveClashBody(c, false, legacy) {
		writeSubError(c, nil)
	}
	a.recordSubscriptionFetch(c)
}

func (a *SUBController) serveClashBody(c *gin.Context, rawDownload bool, legacy bool) bool {
	subId := c.Param("subid")
	scheme, host, hostWithPort, _ := a.subService.ResolveRequest(c)
	var clashSub, header string
	var err error
	if legacy {
		clashSub, header, err = a.subClashService.GetClashLegacy(subId, host)
	} else {
		clashSub, header, err = a.subClashService.GetClash(subId, host)
	}
	if err != nil {
		if errors.Is(err, errNoLegacyClashProxies) {
			c.String(http.StatusUnprocessableEntity, err.Error())
			return true
		}
		writeSubError(c, err)
		return true
	}
	if len(clashSub) == 0 && header == "" {
		return false
	}
	var subReq *SubService
	metadata := a.metadataForSubRequest(func() *SubService {
		if subReq == nil {
			subReq = a.subService.ForRequest(host)
		}
		return subReq
	}, subId, builtinProfileURL(c, scheme, hostWithPort))
	a.ApplyCommonHeaders(c, header, a.updateInterval, metadata.Title, metadata.SupportURL, metadata.ProfileURL, metadata.Announce, a.subEnableRouting, a.subRoutingRules, a.subHideSettings)
	if rawDownload {
		c.Writer.Header().Set("Content-Disposition", `attachment; filename="subscription.yaml"`)
	} else if metadata.Title != "" {
		// Clash clients commonly use Content-Disposition to choose the imported profile name.
		c.Writer.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename*=UTF-8''%s`, url.PathEscape(metadata.Title)))
	}
	c.Data(200, "application/yaml; charset=utf-8", []byte(clashSub))
	return true
}

func builtinProfileURL(c *gin.Context, scheme, hostWithPort string) string {
	// Drop download/format selectors so the opt-in link always opens the HTML page.
	return fmt.Sprintf("%s://%s%s?html=1", scheme, hostWithPort, c.Request.URL.EscapedPath())
}

// ApplyCommonHeaders sets common HTTP headers for subscription responses including user info, update interval, and profile title.
func (a *SUBController) ApplyCommonHeaders(
	c *gin.Context,
	header,
	updateInterval,
	profileTitle string,
	profileSupportUrl string,
	profileUrl string,
	profileAnnounce string,
	profileEnableRouting bool,
	profileRoutingRules string,
	profileHideSettings bool,
) {
	c.Writer.Header().Set("Subscription-Userinfo", header)
	c.Writer.Header().Set("Profile-Update-Interval", updateInterval)

	// Basics
	if profileTitle != "" {
		c.Writer.Header().Set("Profile-Title", "base64:"+base64.StdEncoding.EncodeToString([]byte(profileTitle)))
	}
	if profileSupportUrl != "" {
		c.Writer.Header().Set("Support-Url", profileSupportUrl)
	}
	if profileUrl != "" {
		c.Writer.Header().Set("Profile-Web-Page-Url", profileUrl)
	}
	if profileAnnounce != "" {
		c.Writer.Header().Set("Announce", "base64:"+base64.StdEncoding.EncodeToString([]byte(profileAnnounce)))
	}

	// The Happ tab is Happ-only, so INCY reads it as blank and gets the shared
	// JSON profile instead; INCY takes a routing link of any scheme (#6062).
	incyClient := c.Request != nil && IsIncyClient(c.GetHeader("User-Agent"))
	if incyClient {
		profileEnableRouting, profileRoutingRules = false, ""
	}
	rules, remote, routingErr := resolveRoutingSource(remoteRoutingHapp, profileRoutingRules)
	if strings.TrimSpace(profileRoutingRules) == "" {
		// Happ/INCY fetch the geo files the baked rules reference through this
		// header; unlike the documents, it keeps the profile's own DNS servers.
		rules, remote, routingErr = jsonRoutingHeaderSource(a.subJsonRoutingRules), false, nil
	}
	// The off values undo a previously pushed setting, so they ride the same
	// opt-in as every other Happ header rather than reaching every Happ client.
	happManaged := a.happConfig.AutoDetect && c.Request != nil && IsHappClient(c.GetHeader("User-Agent"))
	if profileEnableRouting {
		c.Writer.Header().Set("Routing-Enable", "true")
	} else if happManaged {
		c.Writer.Header().Set("Routing-Enable", "0")
	}
	if (routingErr == nil || !remote) && strings.TrimSpace(rules) != "" {
		c.Writer.Header().Set("Routing", rules)
	}
	if profileHideSettings {
		c.Writer.Header().Set("Hide-Settings", "1")
	} else if happManaged {
		c.Writer.Header().Set("Hide-Settings", "0")
	}

	ApplyHappHeaders(c, a.happConfig, happManaged)
	ApplyIncyHeaders(c, a.incyConfig, a.incyConfig.AutoDetect && incyClient)
}
