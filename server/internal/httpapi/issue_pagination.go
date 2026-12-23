package httpapi

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/teamva-ai/teamva/server/internal/domain"
	"github.com/teamva-ai/teamva/server/internal/store"
)

func decodeOffsetPageCursor(raw string) (int, bool, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return 0, false, nil
	}
	payload, err := base64.RawURLEncoding.DecodeString(trimmed)
	if err != nil || len(payload) > 512 {
		return 0, false, domain.Invalid("invalid cursor")
	}
	var parsed struct {
		Offset *int `json:"offset"`
	}
	decoder := json.NewDecoder(bytes.NewReader(payload))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&parsed); err != nil || parsed.Offset == nil || *parsed.Offset < 0 || *parsed.Offset > 1_000_000 {
		return 0, false, domain.Invalid("invalid cursor")
	}
	return *parsed.Offset, true, nil
}

func issueListQuery(c *gin.Context) (store.IssueListQuery, error) {
	q := store.IssueListQuery{Search: c.Query("search"), Status: c.Query("status"), Limit: 100}
	if cursorOffset, hasCursor, err := decodeOffsetPageCursor(c.Query("cursor")); err != nil {
		return q, err
	} else if hasCursor {
		q.Offset = cursorOffset
	}
	for _, parameter := range []struct {
		name   string
		target *int
	}{{"limit", &q.Limit}, {"offset", &q.Offset}} {
		if raw, exists := c.Request.URL.Query()[parameter.name]; exists {
			value, err := strconv.Atoi(raw[0])
			if err != nil {
				return q, domain.Invalid("分页参数无效")
			}
			*parameter.target = value
		}
	}
	return q, nil
}
