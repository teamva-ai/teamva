package httpapi

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/teamva-ai/teamva/node/provider/catalog"
	nodeprotocol "github.com/teamva-ai/teamva/protocol/node"
	"github.com/teamva-ai/teamva/server/internal/domain"
	"github.com/gin-gonic/gin"
)

const (
	sessionIdleTTL          = 30 * 24 * time.Hour
	sessionRotationInterval = 15 * time.Minute
	sessionPreviousTokenTTL = 30 * time.Second
	deviceCookieName        = "am_device"
	sessionCookieName       = "am_session"
)

func randomDeviceID() (string, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(raw), nil
}

func (a *API) audit(c *gin.Context, userID, action string, details map[string]any) {
	_ = a.store.AppendAuditEvent(c.Request.Context(), domain.AuditEvent{
		UserID: userID, ActorType: "user", ActorRef: userID,
		Action: action, Outcome: "succeeded", Details: details, TraceID: requestID(c),
	})
}

// Session metadata uses a random browser identifier, never a machine fingerprint.
// This service has no trusted reverse proxy; forwarded client IPs are ignored.
func (a *API) sessionMetaFromRequest(c *gin.Context) (domain.SessionMeta, error) {
	deviceID, err := a.ensureBrowserDeviceID(c)
	if err != nil {
		return domain.SessionMeta{}, err
	}
	return domain.SessionMeta{
		DeviceID: deviceID, IPHMAC: a.store.HMACValue(c.ClientIP()),
		UserAgentHMAC: a.store.HMACValue(strings.TrimSpace(c.GetHeader("User-Agent"))),
	}, nil
}

func (a *API) ensureBrowserDeviceID(c *gin.Context) (string, error) {
	if cookie, err := c.Cookie(deviceCookieName); err == nil && strings.TrimSpace(cookie) != "" {
		return strings.TrimSpace(cookie), nil
	}
	deviceID, err := randomDeviceID()
	if err != nil {
		return "", err
	}
	a.setBrowserCookie(c, deviceCookieName, deviceID, 365*24*3600)
	return deviceID, nil
}

func (a *API) getCSRFToken(c *gin.Context) {
	csrf, err := a.store.GetSessionCSRF(c.Request.Context(), sessionID(c))
	if err != nil {
		respondError(c, err)
		return
	}
	respond(c, http.StatusOK, gin.H{"csrf_token": csrf}, 0)
}

func (a *API) getAuthBootstrap(c *gin.Context) {
	csrf, err := a.store.GetSessionCSRF(c.Request.Context(), sessionID(c))
	if err != nil {
		respondError(c, err)
		return
	}
	user := authenticatedUser(c)
	respond(c, http.StatusOK, gin.H{"csrf_token": csrf, "user": user}, user.Version)
}

func (a *API) getMe(c *gin.Context) {
	user := authenticatedUser(c)
	respond(c, http.StatusOK, user, user.Version)
}

func (a *API) listComputers(c *gin.Context) {
	items, err := a.store.ListComputers(c.Request.Context(), authenticatedUser(c).ID)
	if err != nil {
		respondError(c, err)
		return
	}
	respond(c, http.StatusOK, domain.Page[domain.Computer]{Items: items}, 0)
}

func (a *API) getComputer(c *gin.Context) {
	item, err := a.store.GetComputer(c.Request.Context(), authenticatedUser(c).ID, c.Param("computer_id"))
	if err != nil {
		respondError(c, err)
		return
	}
	respond(c, http.StatusOK, item, item.Version)
}

func (a *API) listAgentServices(c *gin.Context) {
	items, err := a.store.ListAgentServices(c.Request.Context(), authenticatedUser(c).ID, c.Param("computer_id"))
	if err != nil {
		respondError(c, err)
		return
	}
	respond(c, http.StatusOK, domain.Page[domain.AgentService]{Items: items}, 0)
}

type agentProbeRestorer interface {
	GetAgentService(context.Context, string, string) (domain.AgentService, error)
	RestoreAgentServiceStatus(context.Context, string, string, int64, string) error
}

func (a *API) probeAgentService(c *gin.Context) {
	userID := authenticatedUser(c).ID
	serviceID := c.Param("service_id")
	var previousStatus string
	restorer, canRestore := a.store.(agentProbeRestorer)
	if canRestore {
		if prev, err := restorer.GetAgentService(c.Request.Context(), userID, serviceID); err == nil {
			previousStatus = prev.Status
		}
	}
	item, err := a.store.RequestAgentProbe(c.Request.Context(), userID, serviceID)
	if err != nil {
		respondError(c, err)
		return
	}
	if prober, ok := a.runtime.(interface{ Probe(context.Context) error }); ok {
		if err := prober.Probe(c.Request.Context()); err != nil {
			if canRestore {
				restoreCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				_ = restorer.RestoreAgentServiceStatus(restoreCtx, userID, item.ID, item.Version, previousStatus)
			}
			respondError(c, err)
			return
		}
		services, err := a.store.ListAgentServices(c.Request.Context(), userID, item.ComputerID)
		if err != nil {
			respondError(c, err)
			return
		}
		for _, service := range services {
			if service.ID == item.ID {
				item = service
				break
			}
		}
	}
	respond(c, http.StatusAccepted, item, item.Version)
}

func (a *API) diagnoseProgrammingTool(c *gin.Context) {
	provider := strings.ToLower(strings.TrimSpace(c.Param("provider")))
	if _, supported := catalog.Lookup(provider); !supported {
		respondError(c, domain.Invalid("暂不支持诊断该编程工具"))
		return
	}
	if _, err := a.store.GetComputer(c.Request.Context(), authenticatedUser(c).ID, c.Param("computer_id")); err != nil {
		respondError(c, err)
		return
	}
	diagnoser, ok := a.runtime.(interface {
		DiagnoseProvider(context.Context, string) (nodeprotocol.ProviderDiagnostic, error)
	})
	if !ok {
		respondError(c, &domain.Error{Code: "capability_unsupported", Message: "本地 Runtime 不支持工具诊断", HTTPStatus: http.StatusNotImplemented})
		return
	}
	item, err := diagnoser.DiagnoseProvider(c.Request.Context(), provider)
	if err != nil {
		respondError(c, err)
		return
	}
	respond(c, http.StatusOK, item, 0)
}

func (a *API) recycleIdleProgrammingTool(c *gin.Context) {
	provider := strings.ToLower(strings.TrimSpace(c.Param("provider")))
	if _, supported := catalog.Lookup(provider); !supported {
		respondError(c, domain.Invalid("暂不支持回收该编程工具"))
		return
	}
	if _, err := a.store.GetComputer(c.Request.Context(), authenticatedUser(c).ID, c.Param("computer_id")); err != nil {
		respondError(c, err)
		return
	}
	recycler, ok := a.runtime.(interface {
		RecycleIdleProvider(context.Context, string) (nodeprotocol.ProviderRuntimeRecycleResult, error)
	})
	if !ok {
		respondError(c, &domain.Error{Code: "capability_unsupported", Message: "本地 Runtime 不支持空闲实例回收", HTTPStatus: http.StatusNotImplemented})
		return
	}
	item, err := recycler.RecycleIdleProvider(c.Request.Context(), provider)
	if err != nil {
		respondError(c, err)
		return
	}
	respond(c, http.StatusOK, item, 0)
}

func decodeAuditPageCursor(raw string) (time.Time, string, bool, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return time.Time{}, "", false, nil
	}
	payload, err := base64.RawURLEncoding.DecodeString(trimmed)
	if err != nil || len(payload) > 1024 {
		return time.Time{}, "", false, domain.Invalid("invalid cursor")
	}
	var parsed struct {
		OccurredAt string `json:"occurred_at"`
		ID         string `json:"id"`
	}
	decoder := json.NewDecoder(bytes.NewReader(payload))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&parsed); err != nil || parsed.ID == "" || len(parsed.ID) > 256 {
		return time.Time{}, "", false, domain.Invalid("invalid cursor")
	}
	occurredAt, err := time.Parse(time.RFC3339Nano, parsed.OccurredAt)
	if err != nil {
		return time.Time{}, "", false, domain.Invalid("invalid cursor")
	}
	return occurredAt.UTC(), parsed.ID, true, nil
}

func encodeAuditPageCursor(item domain.AuditEvent) string {
	payload, _ := json.Marshal(struct {
		OccurredAt string `json:"occurred_at"`
		ID         string `json:"id"`
	}{
		OccurredAt: item.OccurredAt.UTC().Format(time.RFC3339Nano),
		ID:         item.ID,
	})
	return base64.RawURLEncoding.EncodeToString(payload)
}

type auditEventPager interface {
	ListAuditEventsPage(context.Context, string, string, string, *time.Time, string, int) ([]domain.AuditEvent, bool, error)
}

func (a *API) listAuditEvents(c *gin.Context) {
	cursorTime, cursorID, hasCursor, err := decodeAuditPageCursor(c.Query("cursor"))
	if err != nil {
		respondError(c, err)
		return
	}
	limit := 500
	hasExplicitLimit := false
	if rawLimit := strings.TrimSpace(c.Query("limit")); rawLimit != "" {
		parsed, parseErr := strconv.Atoi(rawLimit)
		if parseErr != nil || parsed < 1 || parsed > 500 {
			respondError(c, domain.Invalid("limit 必须在 1 到 500 之间"))
			return
		}
		limit = parsed
		hasExplicitLimit = true
	}
	userID := authenticatedUser(c).ID
	projectID := c.Query("project_id")
	runID := c.Query("run_id")
	if pager, ok := a.store.(auditEventPager); ok {
		var cursorPtr *time.Time
		if hasCursor {
			cursorPtr = &cursorTime
		}
		items, hasMore, pageErr := pager.ListAuditEventsPage(c.Request.Context(), userID, projectID, runID, cursorPtr, cursorID, limit)
		if pageErr != nil {
			respondError(c, pageErr)
			return
		}
		page := domain.Page[domain.AuditEvent]{Items: items}
		if hasMore && len(items) > 0 {
			page.NextCursor = encodeAuditPageCursor(items[len(items)-1])
		}
		respond(c, http.StatusOK, page, 0)
		return
	}
	items, err := a.store.ListAuditEvents(c.Request.Context(), userID, projectID, runID)
	if err != nil {
		respondError(c, err)
		return
	}
	if hasCursor {
		filtered := make([]domain.AuditEvent, 0, len(items))
		for _, item := range items {
			t := item.OccurredAt.UTC()
			if t.Before(cursorTime) || (t.Equal(cursorTime) && item.ID < cursorID) {
				filtered = append(filtered, item)
			}
		}
		items = filtered
	}
	page := domain.Page[domain.AuditEvent]{Items: items}
	if (hasExplicitLimit || hasCursor) && len(items) > limit {
		page.Items = items[:limit]
		page.NextCursor = encodeAuditPageCursor(page.Items[len(page.Items)-1])
	}
	respond(c, http.StatusOK, page, 0)
}
