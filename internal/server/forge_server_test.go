package server

import (
	"context"
	"fmt"
	"slices"
	"testing"

	cwssaws "github.com/NVIDIA/infra-controller/rest-api/workflow-schema/schema/site-agent/workflows/v1"
	"github.com/gogo/status"
	"google.golang.org/grpc/codes"
	"google.golang.org/protobuf/types/known/emptypb"

	libvirtfilter "github.com/jumpojoy/nico-core-mock/internal/libvirt"
)

// GetAllExpectedMachinesLinked must link each expected machine to the distinct
// visible machine that carries its BMC MAC, and leave unmatched expected
// machines unlinked — rather than collapsing every one onto the first machine.
func TestGetAllExpectedMachinesLinked_MatchesByMAC(t *testing.T) {
	t.Parallel()

	const (
		mac0 = "58:a2:e1:5b:d1:b0"
		mac1 = "58:a2:e1:5b:d1:b1"
	)

	srv := &NICoServerImpl{
		powerChecker: libvirtfilter.NoopChecker{},
		m: map[string]*cwssaws.Machine{
			"machine-0": {
				Id:         &cwssaws.MachineId{Id: "machine-0"},
				Interfaces: []*cwssaws.MachineInterface{{MacAddress: mac0}},
			},
			"machine-1": {
				Id:         &cwssaws.MachineId{Id: "machine-1"},
				Interfaces: []*cwssaws.MachineInterface{{MacAddress: mac1}},
			},
		},
		em: map[string]*cwssaws.ExpectedMachine{
			"em-0": {Id: &cwssaws.UUID{Value: "em-0"}, BmcMacAddress: mac0, ChassisSerialNumber: "A0000"},
			"em-1": {Id: &cwssaws.UUID{Value: "em-1"}, BmcMacAddress: mac1, ChassisSerialNumber: "A0001"},
			// No machine carries this MAC -> must stay unlinked.
			"em-x": {Id: &cwssaws.UUID{Value: "em-x"}, BmcMacAddress: "de:ad:be:ef:00:00", ChassisSerialNumber: "AXXXX"},
		},
	}

	out, err := srv.GetAllExpectedMachinesLinked(context.Background(), &emptypb.Empty{})
	if err != nil {
		t.Fatalf("GetAllExpectedMachinesLinked() error = %v", err)
	}

	got := make(map[string]string, len(out.GetExpectedMachines()))
	for _, l := range out.GetExpectedMachines() {
		got[l.GetExpectedMachineId().GetValue()] = l.GetMachineId().GetId()
	}

	want := map[string]string{
		"em-0": "machine-0",
		"em-1": "machine-1",
		"em-x": "", // unmatched -> nil MachineId
	}
	for emID, wantMID := range want {
		if got[emID] != wantMID {
			t.Errorf("expected machine %q linked to %q, want %q", emID, got[emID], wantMID)
		}
	}

	// Distinct expected machines must not collapse onto the same machine id.
	if got["em-0"] == got["em-1"] {
		t.Errorf("em-0 and em-1 both linked to %q; expected distinct machines", got["em-0"])
	}
}

// A non-empty YAML-seeded link list must not hide expected machines created at
// runtime: seeded links are returned verbatim, and uncovered dynamic expected
// machines are appended (linked by BMC MAC).
func TestGetAllExpectedMachinesLinked_MergesSeedAndDynamic(t *testing.T) {
	t.Parallel()

	const (
		mac0 = "58:a2:e1:5b:d1:b0"
		mac1 = "58:a2:e1:5b:d1:b1"
	)

	srv := &NICoServerImpl{
		powerChecker: libvirtfilter.NoopChecker{},
		m: map[string]*cwssaws.Machine{
			"machine-1": {
				Id:         &cwssaws.MachineId{Id: "machine-1"},
				Interfaces: []*cwssaws.MachineInterface{{MacAddress: mac1}},
			},
		},
		// Seeded link with explicit machine_id (e.g. from inventory YAML).
		linkedExpectedMachines: []*cwssaws.LinkedExpectedMachine{
			{
				ExpectedMachineId: &cwssaws.UUID{Value: "em-seed"},
				BmcMacAddress:     mac0,
				MachineId:         &cwssaws.MachineId{Id: "seed-machine"},
			},
		},
		em: map[string]*cwssaws.ExpectedMachine{
			// Same id as the seeded link -> must not be duplicated.
			"em-seed": {Id: &cwssaws.UUID{Value: "em-seed"}, BmcMacAddress: mac0, ChassisSerialNumber: "A0000"},
			// Runtime-created EM not in the seed -> appended, linked by MAC.
			"em-dyn": {Id: &cwssaws.UUID{Value: "em-dyn"}, BmcMacAddress: mac1, ChassisSerialNumber: "A0001"},
		},
	}

	out, err := srv.GetAllExpectedMachinesLinked(context.Background(), &emptypb.Empty{})
	if err != nil {
		t.Fatalf("GetAllExpectedMachinesLinked() error = %v", err)
	}

	got := make(map[string]string, len(out.GetExpectedMachines()))
	for _, l := range out.GetExpectedMachines() {
		id := l.GetExpectedMachineId().GetValue()
		if _, dup := got[id]; dup {
			t.Errorf("expected machine %q listed more than once", id)
		}
		got[id] = l.GetMachineId().GetId()
	}

	if len(got) != 2 {
		t.Fatalf("got %d expected machines, want 2: %v", len(got), got)
	}
	if got["em-seed"] != "seed-machine" {
		t.Errorf("seeded link em-seed = %q, want %q (explicit YAML link must win)", got["em-seed"], "seed-machine")
	}
	if got["em-dyn"] != "machine-1" {
		t.Errorf("dynamic em-dyn = %q, want %q (linked by MAC)", got["em-dyn"], "machine-1")
	}
}

// CreateVpcPeering must persist the pair Cloud asked for under Cloud's own ID,
// so the peering that inventory discovery reports back is the same object.
func TestVpcPeeringLifecycle(t *testing.T) {
	t.Parallel()

	const (
		peeringID = "10f31516-cf0c-4048-97b2-129d8f8f45db"
		vpcA      = "63b513fa-e8d9-43f0-adfa-673f10194c97"
		vpcB      = "07fa3ea1-5795-4156-bd02-090406006e13"
	)

	srv := &NICoServerImpl{vpp: map[string]*cwssaws.VpcPeering{}}
	ctx := context.Background()
	req := &cwssaws.VpcPeeringCreationRequest{
		Id:        &cwssaws.VpcPeeringId{Value: peeringID},
		VpcId:     &cwssaws.VpcId{Value: vpcA},
		PeerVpcId: &cwssaws.VpcId{Value: vpcB},
	}

	p, err := srv.CreateVpcPeering(ctx, req)
	if err != nil {
		t.Fatalf("CreateVpcPeering() error = %v", err)
	}
	if p.GetId().GetValue() != peeringID {
		t.Errorf("peering ID = %q, want %q", p.GetId().GetValue(), peeringID)
	}
	if p.GetVpcId().GetValue() != vpcA || p.GetPeerVpcId().GetValue() != vpcB {
		t.Errorf("peering pair = (%q, %q), want (%q, %q)",
			p.GetVpcId().GetValue(), p.GetPeerVpcId().GetValue(), vpcA, vpcB)
	}

	// The same pair in reverse order is the same peering, not a second one.
	if _, err := srv.CreateVpcPeering(ctx, &cwssaws.VpcPeeringCreationRequest{
		Id:        &cwssaws.VpcPeeringId{Value: "other-id"},
		VpcId:     &cwssaws.VpcId{Value: vpcB},
		PeerVpcId: &cwssaws.VpcId{Value: vpcA},
	}); err == nil {
		t.Error("CreateVpcPeering() with reversed pair succeeded, want AlreadyExists")
	}

	// Discovery must see it from either side of the pair, and only from those.
	for _, tc := range []struct {
		filter string
		want   int
	}{{vpcA, 1}, {vpcB, 1}, {"", 1}, {"unrelated-vpc", 0}} {
		f := &cwssaws.VpcPeeringSearchFilter{}
		if tc.filter != "" {
			f.VpcId = &cwssaws.VpcId{Value: tc.filter}
		}
		ids, err := srv.FindVpcPeeringIds(ctx, f)
		if err != nil {
			t.Fatalf("FindVpcPeeringIds(%q) error = %v", tc.filter, err)
		}
		if got := len(ids.GetVpcPeeringIds()); got != tc.want {
			t.Errorf("FindVpcPeeringIds(%q) returned %d ids, want %d", tc.filter, got, tc.want)
		}
	}

	list, err := srv.FindVpcPeeringsByIds(ctx, &cwssaws.VpcPeeringsByIdsRequest{
		VpcPeeringIds: []*cwssaws.VpcPeeringId{{Value: peeringID}},
	})
	if err != nil {
		t.Fatalf("FindVpcPeeringsByIds() error = %v", err)
	}
	if len(list.GetVpcPeerings()) != 1 {
		t.Fatalf("FindVpcPeeringsByIds() returned %d peerings, want 1", len(list.GetVpcPeerings()))
	}

	if _, err := srv.DeleteVpcPeering(ctx, &cwssaws.VpcPeeringDeletionRequest{
		Id: &cwssaws.VpcPeeringId{Value: peeringID},
	}); err != nil {
		t.Fatalf("DeleteVpcPeering() error = %v", err)
	}
	ids, err := srv.FindVpcPeeringIds(ctx, &cwssaws.VpcPeeringSearchFilter{})
	if err != nil {
		t.Fatalf("FindVpcPeeringIds() after delete error = %v", err)
	}
	if len(ids.GetVpcPeeringIds()) != 0 {
		t.Errorf("FindVpcPeeringIds() after delete returned %d ids, want 0", len(ids.GetVpcPeeringIds()))
	}
}

// UpdateInstanceConfig must apply the config Cloud sends — attaching and, with a
// nil NetworkSecurityGroupId, detaching the security group — while keeping the
// network config that AllocateInstance resolved, since the instance's interface
// statuses are aligned with it.
func TestUpdateInstanceConfig(t *testing.T) {
	t.Parallel()

	const (
		instanceID = "1face5fd-4867-4551-9c02-ea082e2e8a85"
		nsgID      = "b45da26b-277f-400c-be39-2e939f3c69aa"
	)

	allocatedNetwork := &cwssaws.InstanceNetworkConfig{
		Interfaces: []*cwssaws.InstanceInterfaceConfig{{IpAddress: getStrPtr("10.0.1.5")}},
	}
	srv := &NICoServerImpl{ins: map[string]*cwssaws.Instance{
		instanceID: {
			Id:     &cwssaws.InstanceId{Value: instanceID},
			Config: &cwssaws.InstanceConfig{Network: allocatedNetwork},
		},
	}}
	ctx := context.Background()

	// Attach: Cloud sends the whole config with the NSG set.
	ins, err := srv.UpdateInstanceConfig(ctx, &cwssaws.InstanceConfigUpdateRequest{
		InstanceId: &cwssaws.InstanceId{Value: instanceID},
		Metadata:   &cwssaws.Metadata{Name: "tenant-a-cluster-default-md-wkb6f-s228w"},
		Config: &cwssaws.InstanceConfig{
			NetworkSecurityGroupId: getStrPtr(nsgID),
			Tenant:                 &cwssaws.TenantConfig{TenantOrganizationId: DefaultTenantOrganizationId},
		},
	})
	if err != nil {
		t.Fatalf("UpdateInstanceConfig() attach error = %v", err)
	}
	if got := ins.GetConfig().GetNetworkSecurityGroupId(); got != nsgID {
		t.Errorf("attached NSG = %q, want %q", got, nsgID)
	}
	if got := ins.GetMetadata().GetName(); got != "tenant-a-cluster-default-md-wkb6f-s228w" {
		t.Errorf("metadata name = %q, want the name Cloud sent", got)
	}
	// The config Cloud sends carries no resolved interfaces, so the ones from
	// allocation must survive — Status.Network.Interfaces still describes them.
	if ins.GetConfig().GetNetwork() != allocatedNetwork {
		t.Errorf("network config = %v, want the config from allocation", ins.GetConfig().GetNetwork())
	}
	attachedVersion := ins.GetConfigVersion()
	if attachedVersion == "" {
		t.Error("ConfigVersion is empty, want a version bump")
	}

	// Detach: an absent NetworkSecurityGroupId clears the group.
	ins, err = srv.UpdateInstanceConfig(ctx, &cwssaws.InstanceConfigUpdateRequest{
		InstanceId: &cwssaws.InstanceId{Value: instanceID},
		Config:     &cwssaws.InstanceConfig{Tenant: &cwssaws.TenantConfig{TenantOrganizationId: DefaultTenantOrganizationId}},
	})
	if err != nil {
		t.Fatalf("UpdateInstanceConfig() detach error = %v", err)
	}
	if ins.GetConfig().NetworkSecurityGroupId != nil {
		t.Errorf("NSG = %q after detach, want it cleared", ins.GetConfig().GetNetworkSecurityGroupId())
	}
	if ins.GetConfigVersion() == attachedVersion {
		t.Errorf("ConfigVersion = %q unchanged across updates, want a bump", ins.GetConfigVersion())
	}
	// Metadata is left alone when the request omits it.
	if got := ins.GetMetadata().GetName(); got != "tenant-a-cluster-default-md-wkb6f-s228w" {
		t.Errorf("metadata name = %q after an update without metadata, want it preserved", got)
	}

	// The update must be visible to inventory discovery, not just to the caller.
	list, err := srv.FindInstancesByIds(ctx, &cwssaws.InstancesByIdsRequest{
		InstanceIds: []*cwssaws.InstanceId{{Value: instanceID}},
	})
	if err != nil {
		t.Fatalf("FindInstancesByIds() error = %v", err)
	}
	if len(list.GetInstances()) != 1 {
		t.Fatalf("FindInstancesByIds() returned %d instances, want 1", len(list.GetInstances()))
	}
	if list.GetInstances()[0].GetConfig().NetworkSecurityGroupId != nil {
		t.Error("FindInstancesByIds() still reports an NSG, want the detach to have stuck")
	}

	for _, tc := range []struct {
		name string
		req  *cwssaws.InstanceConfigUpdateRequest
		want codes.Code
	}{
		{"nil request", nil, codes.InvalidArgument},
		{"no instance ID", &cwssaws.InstanceConfigUpdateRequest{}, codes.InvalidArgument},
		{"empty instance ID", &cwssaws.InstanceConfigUpdateRequest{InstanceId: &cwssaws.InstanceId{}}, codes.InvalidArgument},
		{"unknown instance", &cwssaws.InstanceConfigUpdateRequest{
			InstanceId: &cwssaws.InstanceId{Value: "5b1f4f8e-0000-4000-8000-000000000000"},
		}, codes.NotFound},
	} {
		if _, err := srv.UpdateInstanceConfig(ctx, tc.req); status.Code(err) != tc.want {
			t.Errorf("UpdateInstanceConfig(%s) code = %v, want %v", tc.name, status.Code(err), tc.want)
		}
	}
}

// An instance reports the address the inventory gives its machine's primary
// interface, so its gateway can be derived from the address the server really has;
// the inventory wins over a stored machine restored from the state file.
func TestMachinePrimaryAddress(t *testing.T) {
	t.Parallel()

	srv := &NICoServerImpl{
		m: map[string]*cwssaws.Machine{
			"inventory": {Interfaces: []*cwssaws.MachineInterface{
				{PrimaryInterface: true, Address: []string{"10.10.0.10"}},
			}},
			"stored": {Interfaces: []*cwssaws.MachineInterface{
				{PrimaryInterface: false, Address: []string{"10.0.0.9"}},
				{PrimaryInterface: true, Address: []string{"172.16.81.13", "172.16.81.14"}},
			}},
			"no-primary":   {Interfaces: []*cwssaws.MachineInterface{{Address: []string{"10.0.0.9"}}}},
			"no-addresses": {Interfaces: []*cwssaws.MachineInterface{{PrimaryInterface: true}}},
		},
		inventoryAddress: map[string]string{"inventory": "172.16.81.11"},
	}

	tests := []struct {
		name, machineID, want string
	}{
		{name: "inventory address wins over the stored machine", machineID: "inventory", want: "172.16.81.11"},
		{name: "stored machine's primary interface", machineID: "stored", want: "172.16.81.13"},
		{name: "no primary interface", machineID: "no-primary", want: ""},
		{name: "primary interface without addresses", machineID: "no-addresses", want: ""},
		{name: "unknown machine", machineID: "unknown", want: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := srv.machinePrimaryAddress(tt.machineID); got != tt.want {
				t.Errorf("machinePrimaryAddress(%q) = %q, want %q", tt.machineID, got, tt.want)
			}
		})
	}
}

func TestInstanceNVLinkStatus(t *testing.T) {
	t.Parallel()

	const (
		instanceID = "1face5fd-4867-4551-9c02-ea082e2e8a85"
		machineID  = "machine-1"
		partitionA = "aaaaaaaa-0000-4000-c000-000000000000"
		partitionB = "bbbbbbbb-0000-4000-c000-000000000000"
	)

	// nvlinkConfig puts GPU 0, 1, ... into the given partitions.
	nvlinkConfig := func(partitions ...string) *cwssaws.InstanceNVLinkConfig {
		config := &cwssaws.InstanceNVLinkConfig{}
		for i, p := range partitions {
			config.GpuConfigs = append(config.GpuConfigs, &cwssaws.InstanceNVLinkGpuConfig{
				DeviceInstance:     uint32(i),
				LogicalPartitionId: &cwssaws.NVLinkLogicalPartitionId{Value: p},
			})
		}
		return config
	}

	srv := &NICoServerImpl{ins: map[string]*cwssaws.Instance{
		instanceID: {
			Id:        &cwssaws.InstanceId{Value: instanceID},
			MachineId: &cwssaws.MachineId{Id: machineID},
			Config:    &cwssaws.InstanceConfig{},
			Status:    &cwssaws.InstanceStatus{},
		},
	}}
	ctx := context.Background()

	for _, tc := range []struct {
		name   string
		config *cwssaws.InstanceNVLinkConfig
		want   []string
	}{
		{"no NVLink config", nil, nil},
		{"both GPUs in one partition", nvlinkConfig(partitionA, partitionA), []string{partitionA, partitionA}},
		{"GPU 1 moved to another partition", nvlinkConfig(partitionA, partitionB), []string{partitionA, partitionB}},
		{"GPUs taken out of their partitions", nvlinkConfig(), nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := srv.UpdateInstanceConfig(ctx, &cwssaws.InstanceConfigUpdateRequest{
				InstanceId: &cwssaws.InstanceId{Value: instanceID},
				Config:     &cwssaws.InstanceConfig{Nvlink: tc.config},
			}); err != nil {
				t.Fatalf("UpdateInstanceConfig() error = %v", err)
			}
			list, err := srv.FindInstancesByIds(ctx, &cwssaws.InstancesByIdsRequest{
				InstanceIds: []*cwssaws.InstanceId{{Value: instanceID}},
			})
			if err != nil {
				t.Fatalf("FindInstancesByIds() error = %v", err)
			}

			nvl := list.GetInstances()[0].GetStatus().GetNvlink()
			if nvl == nil {
				t.Fatal("instance has no NVLink status")
			}
			if got := nvl.GetConfigsSynced(); got != cwssaws.SyncState_SYNCED {
				t.Errorf("configs synced = %v, want SYNCED", got)
			}
			// NICo REST matches the statuses to the GPU configs by position.
			var got []string
			for i, gpu := range nvl.GetGpuStatuses() {
				got = append(got, gpu.GetLogicalPartitionId().GetValue())
				if guid, want := gpu.GetGpuGuid(), fmt.Sprintf("%s-gpu%d", machineID, i); guid != want {
					t.Errorf("GPU %d has GUID %q, want %q", i, guid, want)
				}
				if domain := gpu.GetDomainId().GetValue(); domain != DefaultNVLinkDomainId {
					t.Errorf("GPU %d is in NVLink domain %q, want %q", i, domain, DefaultNVLinkDomainId)
				}
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("GPUs are in partitions %q, want %q", got, tc.want)
			}
		})
	}
}
