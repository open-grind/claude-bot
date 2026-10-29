package webhook

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	"git.opengrind.org/open-grind/claude-bot/internal/dispatch"
	"git.opengrind.org/open-grind/claude-bot/internal/forgejo"
	"git.opengrind.org/open-grind/claude-bot/internal/lru"
	"git.opengrind.org/open-grind/claude-bot/internal/mention"
)

const (
	maxBodyBytes = 10 << 20
	commentEvent = "issue_comment"
)

type Dispatcher interface {
	Dispatch(dispatch.Request)
}

type Options struct {
	Secret     string
	Bot        forgejo.User
	Mention    string
	Seen       *lru.Set
	Dispatcher Dispatcher
	Logger     *slog.Logger
}

type Handler struct {
	opts Options
}

func New(opts Options) *Handler {
	return &Handler{opts: opts}
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBodyBytes))
	if err != nil {
		status, reason := readFailure(err)
		reject(w, h.opts.Logger, status, reason, "err", err)
		return
	}
	if !signed(h.opts.Secret, body, header(r, "Signature")) {
		reject(w, h.opts.Logger, http.StatusUnauthorized, "invalid signature", "remote", r.RemoteAddr)
		return
	}
	delivery, event := deliveryID(r), header(r, "Event")
	log := h.opts.Logger.With("delivery", delivery)
	if event != commentEvent {
		w.WriteHeader(http.StatusAccepted)
		log.Debug("webhook ignored", "reason", "event", "event", event)
		return
	}
	payload, err := decode(body)
	if err != nil {
		reject(w, log, http.StatusBadRequest, "invalid payload", "err", err)
		return
	}
	w.WriteHeader(http.StatusAccepted)
	h.accept(log, delivery, payload)
}

func signed(secret string, body []byte, signature string) bool {
	got, err := hex.DecodeString(signature)
	if secret == "" || err != nil || len(got) != sha256.Size {
		return false
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	return hmac.Equal(mac.Sum(nil), got)
}

func decode(body []byte) (forgejo.IssueCommentPayload, error) {
	var p forgejo.IssueCommentPayload
	if err := json.Unmarshal(body, &p); err != nil {
		return forgejo.IssueCommentPayload{}, err
	}
	if p.Repository.ID == 0 {
		return forgejo.IssueCommentPayload{}, errors.New("no repository id")
	}
	return p, nil
}

func (h *Handler) accept(log *slog.Logger, delivery string, p forgejo.IssueCommentPayload) {
	log = log.With(
		"repo_id", p.Repository.ID,
		"repo", p.Repository.FullName,
		"issue", p.Issue.Number,
		"comment", p.Comment.ID,
		"user", p.Sender.Login,
	)
	if p.Repository.Private {
		log.Info("webhook ignored", "reason", "private")
		return
	}
	text, reason := h.trigger(p)
	if reason != "" {
		log.Debug("webhook ignored", "reason", reason)
		return
	}
	if !h.fresh(delivery, p.Comment.ID) {
		log.Info("webhook ignored", "reason", "duplicate")
		return
	}
	h.opts.Dispatcher.Dispatch(dispatch.Request{Delivery: delivery, Event: p, Text: text})
	log.Info("webhook accepted")
}

func (h *Handler) trigger(p forgejo.IssueCommentPayload) (text, ignoredReason string) {
	switch {
	case p.Action != "created":
		return "", "action"
	case p.Sender.ID != p.Comment.User.ID:
		return "", "sender is not the author"
	case p.Comment.User.ID == h.opts.Bot.ID || strings.EqualFold(p.Comment.User.Login, h.opts.Bot.Login):
		return "", "self"
	}
	text, ok := mention.Find(p.Comment.Body, h.opts.Mention)
	if !ok {
		return "", "no mention"
	}
	return text, ""
}

func (h *Handler) fresh(delivery string, commentID int64) bool {
	if !h.opts.Seen.Add("comment:" + strconv.FormatInt(commentID, 10)) {
		return false
	}
	return delivery == "" || h.opts.Seen.Add("delivery:"+delivery)
}

func reject(w http.ResponseWriter, log *slog.Logger, status int, reason string, attrs ...any) {
	log.Warn("webhook rejected", append([]any{"reason", reason}, attrs...)...)
	http.Error(w, reason, status)
}

func readFailure(err error) (int, string) {
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		return http.StatusRequestEntityTooLarge, "body too large"
	}
	return http.StatusBadRequest, "unreadable body"
}

func deliveryID(r *http.Request) string {
	if id := header(r, "Delivery"); isUUID(id) {
		return id
	}
	return ""
}

func isUUID(s string) bool {
	if len(s) != 36 {
		return false
	}
	for i := range len(s) {
		switch c := s[i]; i {
		case 8, 13, 18, 23:
			if c != '-' {
				return false
			}
		default:
			if !isLowerHex(c) {
				return false
			}
		}
	}
	return true
}

func isLowerHex(c byte) bool {
	return (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')
}

func header(r *http.Request, name string) string {
	if v := r.Header.Get("X-Forgejo-" + name); v != "" {
		return v
	}
	return r.Header.Get("X-Gitea-" + name)
}
