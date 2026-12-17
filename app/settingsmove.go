package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/timeofmind/data-driven-framework-go/model"
	"github.com/timeofmind/data-driven-framework-go/runtime"
)

// moveStoredSettings brings an app's stored service settings to the rows the
// framework reads (the admin package's DdServiceSetting): once, as a node
// starts, before its listeners open. Up to the admin package, the handler
// sealed a secret into value with its own sealing (seal.go): it is opened
// and given to secret_value, which the framework seals. The services an
// owner set up were kept as the settings of _services, name and kind: each is
// its row of setting "type". A row already moved is left as it is, so the
// step is done again by any node without harm.
func moveStoredSettings(ctx context.Context, reg *runtime.Registry, tokenKey []byte, log *slog.Logger) {
	h, err := reg.Class(settingsClassName)
	if err != nil {
		return // no admin area: nothing stored
	}
	recs, err := h.ListSource(ctx, runtime.Query{Limit: 10000})
	if err != nil {
		return
	}
	agent := map[string]string{}
	var agentRows []*runtime.Record
	for _, r := range recs {
		ln, st, v := r.String("listener"), r.String("setting"), r.String("value")
		switch {
		case ln == "_agent":
			agent[st], agentRows = v, append(agentRows, r)
		case ln == "_services":
			moved := h.New(map[string]any{"listener": st, "setting": "type", "value": v})
			if err := h.Save(ctx, moved); err != nil && !strings.Contains(strings.ToLower(err.Error()), "unique") {
				log.Warn("a service set up could not be moved to its settings row", "service", st, "error", err)
				continue
			}
			if err := h.Delete(ctx, r.ID()); err != nil && !errors.Is(err, runtime.ErrNotFound) {
				log.Warn("a service set up was moved and its old row could not be removed", "service", st, "error", err)
			}
		case strings.HasPrefix(v, sealedPrefix):
			plain, err := unseal(tokenKey, v)
			if err != nil {
				log.Error("a stored secret cannot be opened to be moved; it is to be given again", "listener", ln, "setting", st, "error", err)
				continue
			}
			r.Values["value"], r.Values["secret_value"], r.Values["secret"] = nil, plain, true
			if err := h.Save(ctx, r); err != nil {
				log.Error("a stored secret could not be moved", "listener", ln, "setting", st, "error", err)
			}
		}
	}
	if len(agentRows) > 0 {
		moveAgentSettings(ctx, reg, h, agent, agentRows, log)
	}
	var signinRows []*runtime.Record
	for _, r := range recs {
		if strings.HasPrefix(r.String("listener"), "signin:") {
			signinRows = append(signinRows, r)
		}
	}
	if len(signinRows) > 0 {
		moveSigninSettings(ctx, reg, h, signinRows, log)
	}
}

// moveSigninSettings brings the sign-in providers an owner set up on the
// handler's Sign-in page (the settings of signin:google and signin:oidc —
// client_id, client_secret, enabled, label, issuer; the secret opened above)
// to the signin package's record (DdSignin), and takes the old rows away.
func moveSigninSettings(ctx context.Context, reg *runtime.Registry, h *runtime.Handle, rows []*runtime.Record, log *slog.Logger) {
	signin, err := reg.Class("DdSignin")
	if err != nil {
		return // no signin package: the routing names no signin listener now
	}
	rec, err := reg.Single(ctx, "DdSignin")
	if err != nil {
		log.Warn("the sign-in providers' settings could not be moved", "error", err)
		return
	}
	for _, r := range rows {
		provider := strings.TrimPrefix(r.String("listener"), "signin:")
		if provider != "google" && provider != "oidc" {
			continue
		}
		v := r.String("value")
		if s := r.String("secret_value"); s != "" {
			v = s
		}
		switch r.String("setting") {
		case "enabled":
			rec.Values[provider] = v == "1"
		case "client_id", "client_secret":
			rec.Values[provider+"_"+r.String("setting")] = v
		case "label", "issuer":
			if provider == "oidc" {
				rec.Values["oidc_"+r.String("setting")] = v
			}
		}
	}
	if err := signin.Save(ctx, rec); err != nil {
		log.Warn("the sign-in providers' settings could not be moved", "error", err)
		return
	}
	for _, r := range rows {
		if err := h.Delete(ctx, r.ID()); err != nil && !errors.Is(err, runtime.ErrNotFound) {
			log.Warn("a sign-in provider's setting was moved and its old row could not be removed", "setting", r.String("setting"), "error", err)
		}
	}
}

// moveAgentSettings brings what an owner chose on the handler's Sales Agent
// page (the settings of _agent: enabled, pages, guidance, classes) to the
// agent package's record (DdAgent), and takes the old rows away. A page or a
// kind of record no longer offered is left out.
func moveAgentSettings(ctx context.Context, reg *runtime.Registry, h *runtime.Handle, old map[string]string, rows []*runtime.Record, log *slog.Logger) {
	c := reg.Model.Class("DdAgent")
	if c == nil {
		return // no agent package: the app has no language model now
	}
	rec, err := reg.Single(ctx, "DdAgent")
	if err != nil {
		log.Warn("the Sales Agent's settings could not be moved", "error", err)
		return
	}
	rec.Values["enabled"] = old["enabled"] == "on"
	if old["guidance"] != "" {
		rec.Values["guidance"] = old["guidance"]
	}
	for slot, from := range map[string]string{"pages": "pages", "knows": "classes"} {
		if s := c.Slot(slot); s != nil && old[from] != "" {
			rec.Values[slot] = model.JoinEnums(s.EnumObj, []string{old[from]})
		}
	}
	agent, err := reg.Class("DdAgent")
	if err == nil {
		err = agent.Save(ctx, rec)
	}
	if err != nil {
		log.Warn("the Sales Agent's settings could not be moved", "error", err)
		return
	}
	for _, r := range rows {
		if err := h.Delete(ctx, r.ID()); err != nil && !errors.Is(err, runtime.ErrNotFound) {
			log.Warn("a Sales Agent setting was moved and its old row could not be removed", "setting", r.String("setting"), "error", err)
		}
	}
}

// moveDNSAdded brings the records the handler noted it had put in a zone
// (dd_dns_added: FrameworkDnsAdded, gone) to the dns package's needs, seen:
// so one an admin deleted since stays deleted rather than added again by the
// package's first look at the zone. Once, as a node starts; a need already
// there is left as it is, and the old table is then emptied.
func moveDNSAdded(ctx context.Context, reg *runtime.Registry, log *slog.Logger) {
	h, err := reg.Class("DdDnsNeed")
	if err != nil {
		return // no dns package
	}
	rows, err := reg.QuerySQL(ctx, "SELECT type, name, content FROM dd_dns_added")
	if err != nil || len(rows) == 0 {
		return // never kept, or moved
	}
	for _, r := range rows {
		key := fmt.Sprint(r["type"]) + " " + fmt.Sprint(r["name"]) + " " + fmt.Sprint(r["content"])
		if found, _ := h.List(ctx, runtime.Query{Where: []runtime.Cond{runtime.Eq("key", key)}, Limit: 1}); len(found) > 0 {
			continue
		}
		need := h.New(map[string]any{"key": key, "type": r["type"], "fqdn": r["name"], "content": r["content"], "seen": true})
		if err := h.Save(ctx, need); err != nil {
			log.Warn("a DNS record put in place before could not be noted for the dns package", "record", key, "error", err)
			return
		}
	}
	if _, err := reg.ExecSQL(ctx, "DELETE FROM dd_dns_added"); err != nil {
		log.Warn("the DNS records noted before were moved and the old table could not be emptied", "error", err)
	}
}
