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
	var agentRows, lookRows []*runtime.Record
	for _, r := range recs {
		ln, st, v := r.String("listener"), r.String("setting"), r.String("value")
		switch {
		case ln == "_agent":
			agent[st], agentRows = v, append(agentRows, r)
		case ln == "_look":
			lookRows = append(lookRows, r)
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
	if len(lookRows) > 0 {
		moveLookSettings(ctx, reg, h, lookRows, log)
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
	var checkoutRows []*runtime.Record
	for _, r := range recs {
		ln := r.String("listener")
		if l, routed := reg.Routing.Listeners[ln]; ln == "_checkout" || routed && l.Type == "payment" {
			checkoutRows = append(checkoutRows, r)
		}
	}
	if len(checkoutRows) > 0 {
		moveCheckoutSettings(ctx, reg, h, checkoutRows, log)
	}
	var googleRows []*runtime.Record
	for _, r := range recs {
		ln := r.String("listener")
		if l, routed := reg.Routing.Listeners[ln]; ln == "google" || ln == "_google_search" || routed && l.Type == "google" && ln != "dd_google" {
			googleRows = append(googleRows, r)
		}
	}
	if len(googleRows) > 0 {
		moveGoogleSettings(ctx, reg, h, googleRows, log)
	}
}

// moveGoogleSettings brings what an owner set on the handler's Stats →
// Google page — the google listener's settings (the tag's, their own OAuth
// client, the account's grant, the property and the Search Console property
// verified; the secrets opened above) and how the last try at Search Console
// went (_google_search) — to the google package's record (DdGoogle), and
// takes the old rows away. Whose account it was is not kept: the page says
// so again once someone connects.
func moveGoogleSettings(ctx context.Context, reg *runtime.Registry, h *runtime.Handle, rows []*runtime.Record, log *slog.Logger) {
	google, err := reg.Class("DdGoogle")
	if err != nil {
		return // no google package: a preview, which has no Stats → Google
	}
	rec, err := reg.Single(ctx, "DdGoogle")
	if err != nil {
		log.Warn("the Google settings could not be moved", "error", err)
		return
	}
	for _, r := range rows {
		v := r.String("value")
		if s := r.String("secret_value"); s != "" {
			v = s
		}
		st := r.String("setting")
		if r.String("listener") == "_google_search" {
			switch st {
			case "state":
				if v == "waiting" || v == "failed" {
					rec.Values["search_state"] = v
				}
			case "detail", "method", "proof":
				rec.Values["search_"+st] = v
			}
			continue
		}
		switch st {
		case "measurement_id", "client_id", "client_secret", "refresh_token", "property", "search_property":
			rec.Values[st] = v
		case "site_verification":
			rec.Values["search_proof"] = v
		case "tag":
			rec.Values["tag"] = map[bool]string{true: "off", false: "on"}[v == "off"]
		case "consent":
			if v == "ask" || v == "regional" || v == "none" {
				rec.Values["consent"] = v
			}
		case "track_admins":
			rec.Values["track_admins"] = v == "yes"
		}
	}
	if rec.Values["search_property"] != nil && rec.Values["search_property"] != "" {
		rec.Values["search_state"] = "verified"
	}
	if err := google.Save(ctx, rec); err != nil {
		log.Warn("the Google settings could not be moved", "error", err)
		return
	}
	for _, r := range rows {
		if err := h.Delete(ctx, r.ID()); err != nil && !errors.Is(err, runtime.ErrNotFound) {
			log.Warn("a Google setting was moved and its old row could not be removed", "setting", r.String("setting"), "error", err)
		}
	}
}

// moveCheckoutSettings brings what an owner set on the handler's Payment
// Checkout page — the payment listener's settings (mode, providers, the
// processors' keys, the opened secrets above) and the store's own, kept
// under _checkout (country, where it sells and ships, the offline ways and
// their instructions) — to the commerce package's record (DdShopSettings),
// and takes the old rows away. A way's own words for the payer (label_<way>,
// note_<way>) go to its DdPayWay, which the listener's answer then keeps.
func moveCheckoutSettings(ctx context.Context, reg *runtime.Registry, h *runtime.Handle, rows []*runtime.Record, log *slog.Logger) {
	c := reg.Model.Class("DdShopSettings")
	if c == nil {
		return // no commerce package
	}
	rec, err := reg.Single(ctx, "DdShopSettings")
	if err != nil {
		log.Warn("Payment Checkout's settings could not be moved", "error", err)
		return
	}
	shop := map[string]string{}
	enums := func(slot string, list []string) {
		if s := c.Slot(slot); s != nil && s.EnumObj != nil {
			var kept []string
			for _, v := range list {
				if v = strings.TrimSpace(v); s.EnumObj.HasValue(v) {
					kept = append(kept, v)
				}
			}
			if len(kept) > 0 {
				rec.Values[slot] = model.JoinEnums(s.EnumObj, kept)
			}
		}
	}
	for _, r := range rows {
		v := r.String("value")
		if sv := r.String("secret_value"); sv != "" {
			v = sv
		}
		st := r.String("setting")
		switch {
		case r.String("listener") == "_checkout":
			shop[st] = v
		case st == "providers":
			enums("providers", strings.Split(v, ","))
		case st == "default" && c.Slot("default") != nil && c.Slot("default").EnumObj.HasValue(v):
			rec.Values["default"] = v
		case st != "default" && c.Slot(st) != nil && v != "":
			rec.Values[st] = v
		}
	}
	codes := func(s string) []string {
		return strings.FieldsFunc(strings.ToUpper(s), func(r rune) bool { return r == ',' || r == ' ' || r == ';' || r == '\n' })
	}
	if v := strings.ToUpper(shop["country"]); v != "" && c.Slot("country").EnumObj.HasValue(v) {
		rec.Values["country"] = v
	}
	if shop["sells_to"] == "only" {
		enums("sell_countries", codes(shop["sell_countries"]))
	}
	rec.Values["ships"] = shop["ships"] == "1"
	if shop["ship_to"] == "only" {
		enums("ship_countries", codes(shop["ship_countries"]))
	}
	var offline []string
	for _, o := range []string{"etransfer", "in_person", "bank", "cheque"} {
		if shop["offline_"+o] == "1" {
			offline = append(offline, o)
		}
	}
	enums("offline", offline)
	for _, k := range []string{"etransfer_to", "etransfer_note", "in_person_note", "bank_details", "cheque_note"} {
		if shop[k] != "" {
			rec.Values[k] = shop[k]
		}
	}
	if d := shop["default"]; d != "" && c.Slot("default").EnumObj.HasValue(d) {
		rec.Values["default"] = d
	}
	settings, err := reg.Class("DdShopSettings")
	if err == nil {
		err = settings.Save(ctx, rec)
	}
	if err != nil {
		log.Warn("Payment Checkout's settings could not be moved", "error", err)
		return
	}
	if ways, err := reg.Class("DdPayWay"); err == nil {
		for k, v := range shop {
			field, name := "", ""
			switch {
			case strings.HasPrefix(k, "label_"):
				field, name = "title", strings.TrimPrefix(k, "label_")
			case strings.HasPrefix(k, "note_"):
				field, name = "line", strings.TrimPrefix(k, "note_")
			}
			if field == "" || v == "" {
				continue
			}
			found, _ := ways.List(ctx, runtime.Query{Where: []runtime.Cond{runtime.Eq("name", name)}, Limit: 1})
			w := ways.New(map[string]any{"name": name, "label": name})
			if len(found) > 0 {
				w = found[0]
			}
			w.Values[field] = v
			if err := ways.Save(ctx, w); err != nil {
				log.Warn("a way to pay's words could not be moved", "way", name, "error", err)
			}
		}
	}
	for _, r := range rows {
		if err := h.Delete(ctx, r.ID()); err != nil && !errors.Is(err, runtime.ErrNotFound) {
			log.Warn("a Payment Checkout setting was moved and its old row could not be removed", "setting", r.String("setting"), "error", err)
		}
	}
}

// moveLookSettings brings the look an owner committed on the handler's Look &
// Feel page (the settings of _look: words and numbers, each a JSON object) to
// the admin package's record (DdLook), which keeps them in the same form, and
// takes the old rows away.
func moveLookSettings(ctx context.Context, reg *runtime.Registry, h *runtime.Handle, rows []*runtime.Record, log *slog.Logger) {
	look, err := reg.Class("DdLook")
	if err != nil {
		return // no admin package: nothing to lay it over
	}
	rec, err := reg.Single(ctx, "DdLook")
	if err != nil {
		log.Warn("the committed look could not be moved", "error", err)
		return
	}
	for _, r := range rows {
		if st := r.String("setting"); (st == "words" || st == "numbers") && rec.String(st) == "" {
			rec.Values[st] = r.String("value")
		}
	}
	if err := look.Save(ctx, rec); err != nil {
		log.Warn("the committed look could not be moved", "error", err)
		return
	}
	for _, r := range rows {
		if err := h.Delete(ctx, r.ID()); err != nil && !errors.Is(err, runtime.ErrNotFound) {
			log.Warn("a look setting was moved and its old row could not be removed", "setting", r.String("setting"), "error", err)
		}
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
