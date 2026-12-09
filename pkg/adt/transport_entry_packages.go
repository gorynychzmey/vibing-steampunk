package adt

import (
	"context"
	"fmt"
	"strings"
)

// CheckTransportEntryPackages checks the package of each object an entry
// operation (add, move, remove) names against the package allowlist. An entry
// that is part of an object (LIMU) is checked by the object it belongs to;
// table contents (R3TR TABU, TDAT, VDAT, CDAT) have no package and pass, as
// they do for a transport of copies; an entry whose object cannot be told, or
// whose package cannot be resolved, is refused. Without an allowlist it does
// nothing and sends nothing.
func (c *Client) CheckTransportEntryPackages(ctx context.Context, op string, keys ...TransportObjectKey) error {
	if len(c.config.Safety.AllowedPackages) == 0 {
		return nil
	}
	objs := make([]TransportObjectV2, 0, len(keys))
	for _, k := range keys {
		objs = append(objs, TransportObjectV2{PgmID: k.PgmID, Type: k.Object, Name: k.Name})
	}
	return c.checkEntryPackages(ctx, op, objs, false)
}

// CheckRequestObjectPackages checks every object entry a request and its
// tasks hold, for an operation that carries them all elsewhere (a merge).
// Request attributes (CORR) are not objects and are skipped.
func (c *Client) CheckRequestObjectPackages(ctx context.Context, op, request string) error {
	if len(c.config.Safety.AllowedPackages) == 0 {
		return nil
	}
	details, err := c.transportTree(ctx, request)
	if err != nil {
		return fmt.Errorf("operation '%s': reading %s to check its objects' packages: %w", op, request, err)
	}
	all := append(append([]TransportObjectV2{}, details.RequestObjects...), details.Objects...)
	for _, t := range details.Tasks {
		all = append(all, t.Objects...)
	}
	return c.checkEntryPackages(ctx, op, all, true)
}

func (c *Client) checkEntryPackages(ctx context.Context, op string, objs []TransportObjectV2, skipAttributes bool) error {
	type parent struct{ typ, name string }
	verdict := map[parent]error{}
	seen := map[string]bool{}
	var refused []string
	for _, o := range objs {
		if seen[entryKey(o)] {
			continue
		}
		seen[entryKey(o)] = true
		if !isObjectEntry(o) {
			if skipAttributes {
				continue
			}
			refused = append(refused, fmt.Sprintf("%s: not a repository object, so its package cannot be checked", entryName(o)))
			continue
		}
		if isTableContentsEntry(o) {
			continue
		}
		typ, name, ok := packageObjectOf(o)
		if !ok {
			refused = append(refused, fmt.Sprintf("%s: cannot tell which object it is part of, so its package cannot be checked", entryName(o)))
			continue
		}
		p := parent{typ, name}
		err, done := verdict[p]
		if !done {
			err = c.CheckObjectPackageByName(ctx, typ, name)
			verdict[p] = err
		}
		if err != nil {
			refused = append(refused, fmt.Sprintf("%s: %v", entryName(o), err))
		}
	}
	if len(refused) > 0 {
		return fmt.Errorf("operation '%s' refused: %d object(s) outside the allowed packages %v or not verifiable: %s",
			op, len(refused), c.config.Safety.AllowedPackages, strings.Join(refused, "; "))
	}
	return nil
}
