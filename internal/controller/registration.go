package controller

import (
	"context"
	"errors"
	"time"

	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	shellyv1alpha1 "github.com/LukeEvansTech/shelly-operator/api/v1alpha1"
	"github.com/LukeEvansTech/shelly-operator/internal/fleet"
)

// One per run. Compare only this entry so changes to other devices do
// not interrupt the run. Once the entry changes, start with a new match.
type registration struct {
	raw   string
	entry fleet.RegistryEntry
	err   error
}

var errEntryChanged = errors.New("device registry entry changed")

func (g *registration) load(ctx context.Context, r *ShellyDeviceReconciler, dev *shellyv1alpha1.ShellyDevice) error {
	reg, err := fleet.ReadRegistry(ctx, r.Reader, dev.Namespace, r.RegistryName)
	if err != nil {
		return err
	}
	ok, err := reg.Has(dev.Name)
	if err != nil {
		return err
	}
	if !ok {
		return fleet.ErrNotRegistered
	}
	g.raw = reg[dev.Name]
	g.entry, err = reg.Entry(dev.Name)
	return err
}

func (g *registration) check(ctx context.Context, r *ShellyDeviceReconciler, dev *shellyv1alpha1.ShellyDevice) error {
	if g.err != nil {
		return g.err
	}
	reg, err := fleet.ReadRegistry(ctx, r.Reader, dev.Namespace, r.RegistryName)
	if err == nil && reg[dev.Name] != g.raw {
		var ok bool
		if ok, err = reg.Has(dev.Name); err == nil {
			err = fleet.ErrNotRegistered
			if ok {
				err = errEntryChanged
			}
		}
	}
	g.err = err
	return err
}

func (g *registration) finish(ctx context.Context, r *ShellyDeviceReconciler, dev *shellyv1alpha1.ShellyDevice, result ctrl.Result) (ctrl.Result, error) {
	err := g.check(ctx, r, dev)
	if err == nil {
		return result, nil
	}
	r.pruneClients(client.ObjectKeyFromObject(dev), nil)
	if errors.Is(err, errEntryChanged) {
		return ctrl.Result{RequeueAfter: time.Second}, nil
	}
	return r.finishUnregistered(ctx, dev, err)
}

// Check immediately before each Secret read, including either Wi-Fi network.
type checkedReader struct {
	client.Reader
	check func(context.Context) error
}

func (r checkedReader) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	if err := r.check(ctx); err != nil {
		return err
	}
	return r.Reader.Get(ctx, key, obj, opts...)
}
