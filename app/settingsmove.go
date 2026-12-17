package app

import (
	"context"
	"errors"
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
