package handler

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/Deta0ne/project-go-be/internal/domain"
	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

// wsWriteTimeout bounds how long a single frame write may take. The server's
// overall WriteTimeout is disabled for the WS upgrade path (see Subscribe),
// so this per-frame deadline is what protects the connection goroutine from
// a slow or stuck TCP peer.
const wsWriteTimeout = 10 * time.Second

// wsPingInterval keeps the connection alive through proxies and NAT that drop
// idle TCP. Also doubles as our liveness probe: a failed ping cancels the
// connection context and tears down the read/write loops.
const wsPingInterval = 30 * time.Second

type ChatHandler struct {
	chat domain.ChatServicer
	// wsOriginPatterns is forwarded to websocket.AcceptOptions so the upgrade
	// handshake accepts exactly the browser origins CORS accepts — the two
	// guards MUST stay in sync or the REST and WS tier will diverge.
	// Empty list keeps the library default (same-origin only).
	wsOriginPatterns []string
}

func NewChatHandler(chat domain.ChatServicer, wsOriginPatterns []string) *ChatHandler {
	return &ChatHandler{chat: chat, wsOriginPatterns: wsOriginPatterns}
}

type sendMessageRequest struct {
	Content string `json:"content"`
}

func (h *ChatHandler) Send(w http.ResponseWriter, r *http.Request) {
	callerID, ok := domain.UserIDFromContext(r.Context())
	if !ok {
		writeJSONError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	projectID := r.PathValue("id")
	if projectID == "" {
		writeJSONError(w, http.StatusBadRequest, "project id is required")
		return
	}

	var req sendMessageRequest
	if err := decodeJSONBody(w, r, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}

	msg, err := h.chat.SendMessage(r.Context(), callerID, projectID, req.Content)
	if err != nil {
		writeChatError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, msg)
}

func (h *ChatHandler) List(w http.ResponseWriter, r *http.Request) {
	callerID, ok := domain.UserIDFromContext(r.Context())
	if !ok {
		writeJSONError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	projectID := r.PathValue("id")
	if projectID == "" {
		writeJSONError(w, http.StatusBadRequest, "project id is required")
		return
	}

	q := r.URL.Query()
	beforeID := q.Get("before")
	limit, _ := strconv.Atoi(q.Get("limit"))

	messages, err := h.chat.ListMessages(r.Context(), callerID, projectID, beforeID, limit)
	if err != nil {
		writeChatError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, messages)
}

func (h *ChatHandler) Delete(w http.ResponseWriter, r *http.Request) {
	callerID, ok := domain.UserIDFromContext(r.Context())
	if !ok {
		writeJSONError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	messageID := r.PathValue("messageId")
	if messageID == "" {
		writeJSONError(w, http.StatusBadRequest, "message id is required")
		return
	}
	if err := h.chat.DeleteMessage(r.Context(), callerID, messageID); err != nil {
		writeChatError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// Subscribe upgrades the HTTP connection to WebSocket and streams every new
// message in the project room to the client until either side closes.
//
// Protocol: server -> client only. Clients post new messages over REST
// (POST /projects/{id}/messages); the WS channel is purely a live feed.
// Each outbound frame is a JSON-encoded domain.MessageView.
//
// The three concurrent pumps (read drain, keepalive ping, message write)
// share a single cancelable context so a failure on any one tears down the
// other two cleanly — no goroutine leaks.
func (h *ChatHandler) Subscribe(w http.ResponseWriter, r *http.Request) {
	callerID, ok := domain.UserIDFromContext(r.Context())
	if !ok {
		writeJSONError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	projectID := r.PathValue("id")
	if projectID == "" {
		writeJSONError(w, http.StatusBadRequest, "project id is required")
		return
	}

	// Authorize BEFORE the upgrade so non-members still get an HTTP 403/404
	// response instead of a generic WebSocket handshake failure.
	ch, unsubscribe, err := h.chat.Subscribe(r.Context(), callerID, projectID)
	if err != nil {
		writeChatError(w, err)
		return
	}
	defer unsubscribe()

	// The global server WriteTimeout (35s) would kill a long-lived WS. Clear
	// it on the underlying connection so only our per-frame deadline applies.
	// http.ResponseController is the idiomatic way to reach past middleware
	// wrappers down to the real net.Conn deadlines.
	rc := http.NewResponseController(w)
	_ = rc.SetWriteDeadline(time.Time{})
	_ = rc.SetReadDeadline(time.Time{})

	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{
		// OriginPatterns mirrors the HTTP CORS allow-list so cross-origin
		// browser clients (e.g. Next.js dev server on a different port) can
		// complete the handshake. Library default rejects cross-origin
		// upgrades, which is what we want for same-origin deployments.
		OriginPatterns: h.wsOriginPatterns,
	})
	if err != nil {
		// Accept already wrote an HTTP error if the handshake failed.
		return
	}
	defer conn.CloseNow()

	ctx, stop := context.WithCancel(r.Context())
	defer stop()

	go func() {
		pumpReader(ctx, conn)
		stop()
	}()
	go func() {
		pumpPings(ctx, conn)
		stop()
	}()

	pumpMessages(ctx, conn, ch)
	_ = conn.Close(websocket.StatusNormalClosure, "bye")
}

// pumpReader drains the connection so control frames (ping/pong/close) are
// processed by the library. We don't expect any meaningful client-to-server
// frames yet — any error (normal close included) ends the session.
func pumpReader(ctx context.Context, conn *websocket.Conn) {
	for {
		if _, _, err := conn.Read(ctx); err != nil {
			return
		}
	}
}

// pumpPings sends periodic application-level pings. Proxies and NATs that
// drop idle TCP get kept alive; dead peers surface as a ping timeout,
// which returns and cancels the shared context via the caller's stop().
func pumpPings(ctx context.Context, conn *websocket.Conn) {
	ticker := time.NewTicker(wsPingInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			pingCtx, cancel := context.WithTimeout(ctx, wsWriteTimeout)
			err := conn.Ping(pingCtx)
			cancel()
			if err != nil {
				return
			}
		}
	}
}

// pumpMessages is the only producer of outbound frames. It exits on context
// cancellation, hub unsubscribe (channel close), or any write failure.
func pumpMessages(ctx context.Context, conn *websocket.Conn, ch <-chan domain.MessageView) {
	for {
		select {
		case <-ctx.Done():
			return
		case msg, ok := <-ch:
			if !ok {
				return
			}
			writeCtx, cancel := context.WithTimeout(ctx, wsWriteTimeout)
			err := wsjson.Write(writeCtx, conn, msg)
			cancel()
			if err != nil {
				return
			}
		}
	}
}

// writeChatError centralizes the sentinel-error -> HTTP-status mapping for
// chat operations. Membership errors are flattened to 404 so non-members
// cannot distinguish "project does not exist" from "I am not in this project".
func writeChatError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, domain.ErrMessageNotFound):
		writeJSONError(w, http.StatusNotFound, "message not found")
	case errors.Is(err, domain.ErrProjectNotFound):
		writeJSONError(w, http.StatusNotFound, "project not found")
	case errors.Is(err, domain.ErrNotProjectMember):
		writeJSONError(w, http.StatusNotFound, "project not found")
	case errors.Is(err, domain.ErrInsufficientRole):
		writeJSONError(w, http.StatusForbidden, "insufficient role")
	case errors.Is(err, domain.ErrNotMessageAuthor):
		writeJSONError(w, http.StatusForbidden, "only the author can modify this message")
	case errors.Is(err, domain.ErrMessageEmpty):
		writeJSONError(w, http.StatusBadRequest, "message content is required")
	case errors.Is(err, domain.ErrMessageTooLong):
		writeJSONError(w, http.StatusBadRequest, "message content exceeds maximum length")
	default:
		writeJSONError(w, http.StatusInternalServerError, "internal server error")
	}
}
