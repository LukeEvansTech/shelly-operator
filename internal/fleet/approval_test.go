package fleet

import (
	"testing"

	shellyv1alpha1 "github.com/LukeEvansTech/shelly-operator/api/v1alpha1"
)

func TestApproved(t *testing.T) {
	const id, addr = "shellyplusplugs-aabbccddee01", "10.32.8.38"
	approval := func(id, addr string) *shellyv1alpha1.DeviceApproval {
		return &shellyv1alpha1.DeviceApproval{DeviceID: id, Address: addr}
	}
	cases := []struct {
		name             string
		approval         *shellyv1alpha1.DeviceApproval
		statusID, status string
		want             bool
	}{
		{"no approval", nil, id, addr, false},
		{"id and address match", approval(id, addr), id, addr, true},
		{"id changed", approval(id, addr), "shellyplusplugs-aabbccddee02", addr, false},
		{"address changed", approval(id, addr), id, "10.32.8.39", false},
		{"port changed", approval(id, addr), id, addr + ":8080", false},
		{"id not yet reported", approval(id, addr), "", addr, false},
		{"empty approval never matches", approval("", ""), "", "", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			d := dev("")
			d.Spec.Approval = c.approval
			d.Status.DeviceID, d.Status.Address = c.statusID, c.status
			if got := Approved(d); got != c.want {
				t.Errorf("Approved() = %v, want %v", got, c.want)
			}
		})
	}
}
