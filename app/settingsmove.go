package app

import (
	"context"
	"errors"
	"log/slog"
	"strings"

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
	for _, r := range recs {
		ln, st, v := r.String("listener"), r.String("setting"), r.String("value")
		switch {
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
}
