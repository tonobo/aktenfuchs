package mcp

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"strings"

	"aktenfuchs/internal/httpx"
)

// The protocol since 2026-07-28 has no handshake: each request says in _meta
// which version it speaks, and headers repeat what a proxy may want to know.
const (
	modernVersion = "2026-07-28"

	metaVersion      = "io.modelcontextprotocol/protocolVersion"
	metaCapabilities = "io.modelcontextprotocol/clientCapabilities"
	metaServer       = "io.modelcontextprotocol/serverInfo"

	headerVersion = "MCP-Protocol-Version"

	codeHeader  = -32020
	codeVersion = -32022

	// How long a client may keep the list of tools. It names categories and
	// owners, which change seldom.
	listTTL = 5 * 60 * 1000 // milliseconds
)

// envelope is the part of params that every modern request has.
type envelope struct {
	Name string                     `json:"name"`
	Meta map[string]json.RawMessage `json:"_meta"`
}

func (e envelope) version() (v string) {
	_ = json.Unmarshal(e.Meta[metaVersion], &v)
	return v
}

func unsupported(asked string) *rpcError {
	return &rpcError{Code: codeVersion, Message: "This protocol version is not supported.",
		Data: object{"supported": append([]string{modernVersion}, versions...), "requested": asked}}
}

// modern answers one request of the new protocol. The status tells proxies and
// clients of both kinds what the matter is.
func (s *service) modern(ctx context.Context, w http.ResponseWriter, r *http.Request, q request, e envelope) error {
	refuse := func(status int, err *rpcError) error {
		id := q.ID
		if len(id) == 0 {
			id = json.RawMessage("null")
		}
		return httpx.JSON(w, status, response{Version: "2.0", ID: id, Error: err})
	}
	version, header := e.version(), r.Header.Get(headerVersion)
	switch {
	case version != "" && header != version:
		return refuse(http.StatusBadRequest, &rpcError{Code: codeHeader, Message: headerVersion + " and _meta do not name the same version."})
	case version == "":
		return refuse(http.StatusBadRequest, &rpcError{Code: codeParams, Message: metaVersion + " is missing in _meta."})
	case version != modernVersion:
		return refuse(http.StatusBadRequest, unsupported(version))
	case headerText(r.Header.Get("Mcp-Method")) != q.Method:
		return refuse(http.StatusBadRequest, &rpcError{Code: codeHeader, Message: "Mcp-Method does not name the method."})
	case q.Method == "tools/call" && headerText(r.Header.Get("Mcp-Name")) != e.Name:
		return refuse(http.StatusBadRequest, &rpcError{Code: codeHeader, Message: "Mcp-Name does not name the tool."})
	}
	if len(q.ID) == 0 {
		w.WriteHeader(http.StatusAccepted)
		return nil
	}
	var can map[string]any
	if json.Unmarshal(e.Meta[metaCapabilities], &can) != nil || can == nil {
		return refuse(http.StatusBadRequest, &rpcError{Code: codeParams, Message: metaCapabilities + " is missing in _meta."})
	}
	var out object
	var err error
	switch q.Method {
	case "server/discover":
		out = object{"supportedVersions": append([]string{modernVersion}, versions...), "capabilities": object{"tools": object{}}, "instructions": instructions}
	case "tools/list", "tools/call":
		out, err = s.handle(ctx, q)
	default:
		return refuse(http.StatusNotFound, errMethod)
	}
	if err != nil {
		return refuse(http.StatusOK, s.rpcError(ctx, q.Method, err))
	}
	if q.Method != "tools/call" {
		out["ttlMs"], out["cacheScope"] = listTTL, "private"
	}
	out["resultType"], out["_meta"] = "complete", object{metaServer: serverInfo}
	return httpx.JSON(w, http.StatusOK, response{Version: "2.0", ID: q.ID, Result: out})
}

// headerText reads a header that may be packed because of its characters.
func headerText(v string) string {
	packed, ok := strings.CutPrefix(v, "=?base64?")
	packed, end := strings.CutSuffix(packed, "?=")
	if b, err := base64.StdEncoding.DecodeString(packed); ok && end && err == nil {
		return string(b)
	}
	return v
}
