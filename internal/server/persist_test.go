package server

import (
	"context"
	"path/filepath"
	"testing"

	cwssaws "github.com/NVIDIA/infra-controller/rest-api/workflow-schema/schema/site-agent/workflows/v1"

	"github.com/jumpojoy/nico-core-mock/internal/config"
)

// A network security group a tenant created must survive a restart: NICo REST
// soft-deletes a group the site stops reporting, and with it every instance
// create that names the group fails.
func TestNetworkSecurityGroupSurvivesRestart(t *testing.T) {
	t.Parallel()

	stateFile := filepath.Join(t.TempDir(), "forge-state.json")
	id := "0efeff7e-2d09-49c2-9b0e-a6dbcb90cd61"

	before := NewFromInventory(&config.Inventory{}, nil, nil)
	before.stateFile = stateFile
	if _, err := before.CreateNetworkSecurityGroup(context.Background(), &cwssaws.CreateNetworkSecurityGroupRequest{
		Id:                   &id,
		TenantOrganizationId: "test-org",
		Metadata:             &cwssaws.Metadata{Name: "allow-all"},
		NetworkSecurityGroupAttributes: &cwssaws.NetworkSecurityGroupAttributes{
			StatefulEgress: true,
		},
	}); err != nil {
		t.Fatalf("CreateNetworkSecurityGroup: %v", err)
	}
	if err := before.persistState(); err != nil {
		t.Fatalf("persistState: %v", err)
	}

	after := NewFromInventory(&config.Inventory{}, nil, nil)
	after.stateFile = stateFile
	if err := after.loadPersistedState(); err != nil {
		t.Fatalf("loadPersistedState: %v", err)
	}

	ids, err := after.FindNetworkSecurityGroupIds(context.Background(), &cwssaws.FindNetworkSecurityGroupIdsRequest{})
	if err != nil {
		t.Fatalf("FindNetworkSecurityGroupIds: %v", err)
	}
	found := false
	for _, got := range ids.GetNetworkSecurityGroupIds() {
		found = found || got == id
	}
	if !found {
		t.Fatalf("group %s not listed after restart: %v", id, ids.GetNetworkSecurityGroupIds())
	}

	groups, err := after.FindNetworkSecurityGroupsByIds(context.Background(), &cwssaws.FindNetworkSecurityGroupsByIdsRequest{
		NetworkSecurityGroupIds: []string{id},
	})
	if err != nil {
		t.Fatalf("FindNetworkSecurityGroupsByIds: %v", err)
	}
	if n := len(groups.GetNetworkSecurityGroups()); n != 1 {
		t.Fatalf("got %d groups, want 1", n)
	}
	got := groups.GetNetworkSecurityGroups()[0]
	if got.GetTenantOrganizationId() != "test-org" || got.GetMetadata().GetName() != "allow-all" || !got.GetAttributes().GetStatefulEgress() {
		t.Fatalf("restored group lost its fields: %v", got)
	}
}
