package controller

import (
	"context"
	"strconv"
	"time"
)

const (
	inventoryCondition = "InventoryRead"
	inventoryTimeout   = 5 * time.Second
)

// inventoryRPC is implemented by the reconcile's bounded Shelly client.
type inventoryRPC interface {
	Call(context.Context, string, any, any) error
}

type inventoryCounts struct {
	scripts, hooks *int
}

// Only decode the ID. An absent or unrecognised list is different from [].
type inventoryItem struct {
	ID *int `json:"id"`
}

func countItems(items []inventoryItem) *int {
	if items == nil {
		return nil
	}
	for _, item := range items {
		if item.ID == nil || *item.ID < 0 {
			return nil
		}
	}
	n := len(items)
	return &n
}

// inventoryTarget captures eligibility before any API write can refresh dev.
// A different approval changes generation, even if the address stays put.
type inventoryTarget struct {
	address    string
	generation int64
}

func readInventory(ctx context.Context, c inventoryRPC, initial, current inventoryTarget) inventoryCounts {
	var counts inventoryCounts
	if initial.address == "" || initial != current {
		return counts
	}
	// Leave time to finish the normal reconcile if the device is slow.
	if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) <= 2*inventoryTimeout {
		return counts
	}
	ctx, cancel := context.WithTimeout(ctx, inventoryTimeout)
	defer cancel()
	var scripts struct {
		Items []inventoryItem `json:"scripts"`
	}
	if ctx.Err() == nil && c.Call(ctx, "Script.List", nil, &scripts) == nil {
		counts.scripts = countItems(scripts.Items)
	}
	var hooks struct {
		Items []inventoryItem `json:"hooks"`
	}
	if ctx.Err() == nil && c.Call(ctx, "Webhook.List", nil, &hooks) == nil {
		counts.hooks = countItems(hooks.Items)
	}
	return counts
}

func countText(n *int) string {
	if n == nil {
		return "unknown"
	}
	return strconv.Itoa(*n)
}
