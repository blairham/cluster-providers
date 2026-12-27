// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package eks

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	ekstypes "github.com/aws/aws-sdk-go-v2/service/eks/types"

	"github.com/blairham/cluster-providers/cluster"
)

// creating returns setup's provider with Create set: one node group, the
// Pod Identity agent, and a fake that has no agent yet.
func creating(t *testing.T) (*provider, *fakeAPI) {
	t.Helper()
	p, f, _ := setup(t)
	f.agent = false
	p.opts = Options{
		Region:      "us-east-1",
		Version:     "1.33",
		RoleARN:     "arn:aws:iam::000000000000:role/cluster",
		Subnets:     []string{"subnet-a", "subnet-b"},
		Create:      true,
		PodIdentity: true,
		NodeGroups: []NodeGroupOptions{{
			Name: "general", NodeRoleARN: "arn:aws:iam::000000000000:role/node",
			InstanceTypes: []string{"m7i.large"}, Min: 1, Desired: 2, Max: 3,
			Labels: map[string]string{"example.dev/plane": "general"},
			Taints: []string{"dedicated=web:NoSchedule", "spot:PreferNoSchedule"},
		}},
	}
	if err := check(p.opts, p.settings); err != nil {
		t.Fatal(err)
	}
	return p, f
}

// Without create, a missing cluster is refused as unsupported and nothing
// is created; the plan says so.
func TestWithoutCreateAMissingClusterIsNeverCreated(t *testing.T) {
	p, f, _ := setup(t)
	_, err := p.Ensure(t.Context(), cluster.Request{Ref: cluster.Ref{Name: "new"}})
	if !errors.Is(err, cluster.ErrUnsupported) || !strings.Contains(err.Error(), "create was not asked for") {
		t.Errorf("Ensure of a missing cluster without create: %v, want ErrUnsupported naming create", err)
	}
	plan, err := p.Plan(t.Context(), cluster.Ref{Name: "new"})
	if err != nil || plan.Exists || plan.Create || plan.NodeGroups != nil || plan.PodIdentity {
		t.Errorf("Plan without create = %+v, %v; want nothing to create", plan, err)
	}
	if c := f.changed(); len(c) != 0 {
		t.Errorf("calls that change something: %q, want none", c)
	}
}

// Plan reports what Ensure would create, and creates nothing.
func TestPlanIsReadOnly(t *testing.T) {
	p, f := creating(t)
	var planner Planner = p
	plan, err := planner.Plan(t.Context(), cluster.Ref{Name: "new"})
	if err != nil {
		t.Fatal(err)
	}
	if !plan.Create || plan.Exists || plan.Cluster != "new" || plan.Region != "us-east-1" || plan.Version != "1.33" ||
		!plan.PodIdentity || len(plan.NodeGroups) != 1 || plan.NodeGroups[0].Name != "general" {
		t.Errorf("Plan = %+v", plan)
	}
	// A cluster someone else owns: nothing would be created on it.
	plan, err = p.Plan(t.Context(), cluster.Ref{Name: "web"})
	if err != nil || !plan.Exists || plan.Create || plan.NodeGroups != nil || plan.PodIdentity {
		t.Errorf("Plan of an unowned cluster = %+v, %v", plan, err)
	}
	if c := f.changed(); len(c) != 0 {
		t.Errorf("Plan changed something: %q", c)
	}
	var oe *cluster.OptionsError
	if _, err := p.Plan(t.Context(), cluster.Ref{Name: "-bad"}); !errors.As(err, &oe) {
		t.Errorf("Plan of a name EKS refuses: %v, want an OptionsError", err)
	}
}

// With create, a missing cluster is created tagged with the owner, then its
// node groups, then the agent; a second Ensure changes nothing.
func TestCreateMakesATaggedClusterWithItsNodeGroups(t *testing.T) {
	p, f := creating(t)
	ref := cluster.Ref{Name: "new"}
	info, err := p.Ensure(t.Context(), cluster.Request{Ref: ref})
	if err != nil {
		t.Fatal(err)
	}
	if !info.Created || info.Owner != "me" || info.Ref != ref || info.ID == "" {
		t.Errorf("info = %+v, want created and owned by me", info)
	}
	want := []string{"CreateCluster new", "CreateNodegroup new/general", "CreateAddon new/" + podIdentityAgent}
	if c := f.changed(); !slices.Equal(c, want) {
		t.Fatalf("calls %q, want %q", c, want)
	}
	in := f.clusterIns[0]
	if in.Tags[OwnerTag] != "me" || aws.ToString(in.Version) != "1.33" ||
		aws.ToString(in.RoleArn) != p.opts.RoleARN || !slices.Equal(in.ResourcesVpcConfig.SubnetIds, p.opts.Subnets) ||
		!aws.ToBool(in.AccessConfig.BootstrapClusterCreatorAdminPermissions) {
		t.Errorf("CreateCluster input %+v", in)
	}
	g := f.groupIns[0]
	wantTaints := []ekstypes.Taint{
		{Key: aws.String("dedicated"), Value: aws.String("web"), Effect: ekstypes.TaintEffectNoSchedule},
		{Key: aws.String("spot"), Effect: ekstypes.TaintEffectPreferNoSchedule},
	}
	if g.Tags[OwnerTag] != "me" || aws.ToString(g.NodeRole) != "arn:aws:iam::000000000000:role/node" ||
		!slices.Equal(g.Subnets, p.opts.Subnets) || g.Labels["example.dev/plane"] != "general" ||
		aws.ToInt32(g.ScalingConfig.MinSize) != 1 || aws.ToInt32(g.ScalingConfig.DesiredSize) != 2 ||
		aws.ToInt32(g.ScalingConfig.MaxSize) != 3 || len(g.Taints) != len(wantTaints) {
		t.Errorf("CreateNodegroup input %+v", g)
	}
	for i, w := range wantTaints {
		if taint(g.Taints[i]) != taint(w) || aws.ToString(g.Taints[i].Value) != aws.ToString(w.Value) {
			t.Errorf("taint %d = %s, want %s", i, taint(g.Taints[i]), taint(w))
		}
	}

	again, err := p.Ensure(t.Context(), cluster.Request{Ref: ref})
	if err != nil || again.Created || again.ID != info.ID || again.Owner != "me" {
		t.Errorf("a second Ensure: %+v, %v", again, err)
	}
	if c := f.changed(); len(c) != len(want) {
		t.Errorf("a second Ensure changed something: %q", c)
	}
	plan, err := p.Plan(t.Context(), ref)
	if err != nil || !plan.Exists || plan.Create || plan.Owner != "me" || plan.Version != "1.33" ||
		plan.NodeGroups != nil || plan.PodIdentity {
		t.Errorf("Plan after Ensure = %+v, %v; want nothing left to create", plan, err)
	}
	if looked, err := p.Lookup(t.Context(), ref); err != nil || looked.Owner != "me" {
		t.Errorf("Lookup = %+v, %v; want owned by me", looked, err)
	}
}

// Delete removes an owned cluster, its node groups first, and waits until
// it is gone; deleting it again is not an error.
func TestDeleteRemovesAnOwnedCluster(t *testing.T) {
	p, f := creating(t)
	ref := cluster.Ref{Name: "new"}
	if _, err := p.Ensure(t.Context(), cluster.Request{Ref: ref}); err != nil {
		t.Fatal(err)
	}
	if err := p.Delete(t.Context(), ref); err != nil {
		t.Fatal(err)
	}
	c := f.changed()
	if want := []string{"DeleteNodegroup new/general", "DeleteCluster new"}; !slices.Equal(c[3:], want) {
		t.Errorf("Delete's calls %q, want %q", c[3:], want)
	}
	if _, err := p.Lookup(t.Context(), ref); !errors.Is(err, cluster.ErrNotFound) {
		t.Errorf("Lookup after Delete: %v, want ErrNotFound", err)
	}
	if err := p.Delete(t.Context(), ref); err != nil {
		t.Errorf("a second Delete: %v", err)
	}
}

// A cluster without the caller's owner tag is never deleted, and with
// create, never ensured without Adopt; Adopt tags it and adds nothing.
func TestAnUnownedClusterIsNeverTouched(t *testing.T) {
	p, f := creating(t)
	ref := cluster.Ref{Name: "web"}
	for _, owner := range []string{"", "someone-else"} {
		f.clusters["web"].Tags = map[string]string{}
		if owner != "" {
			f.clusters["web"].Tags[OwnerTag] = owner
		}
		var no *cluster.NotOwnedError
		if err := p.Delete(t.Context(), ref); !errors.As(err, &no) || no.Owner != owner {
			t.Errorf("Delete of a cluster owned by %q: %v, want NotOwnedError", owner, err)
		}
		if _, err := p.Ensure(t.Context(), cluster.Request{Ref: ref}); !errors.As(err, &no) || no.Owner != owner {
			t.Errorf("Ensure of a cluster owned by %q: %v, want NotOwnedError", owner, err)
		}
	}
	if c := f.changed(); len(c) != 0 {
		t.Fatalf("an unowned cluster was changed: %q", c)
	}
	if _, ok := f.clusters["web"]; !ok {
		t.Fatal("the unowned cluster is gone")
	}
	info, err := p.Ensure(t.Context(), cluster.Request{Ref: ref, Adopt: true})
	if err != nil || info.Owner != "me" || info.Created {
		t.Errorf("Ensure with Adopt: %+v, %v", info, err)
	}
	if c := f.changed(); !slices.Equal(c, []string{"TagResource web"}) {
		t.Errorf("Adopt's calls %q, want only the tag", c)
	}
}

// Waiting honors the context: a canceled Ensure returns at once, and the
// cluster it started, already tagged, is finished by the next Ensure or
// removed by Delete.
func TestWaitingHonorsTheContext(t *testing.T) {
	p, f := creating(t)
	p.poll = time.Hour
	ref := cluster.Ref{Name: "new"}
	f.hold = true
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := p.Ensure(ctx, cluster.Request{Ref: ref})
	if !errors.Is(err, context.DeadlineExceeded) || time.Since(start) > 10*time.Second {
		t.Fatalf("Ensure past its deadline: %v after %v, want DeadlineExceeded at once", err, time.Since(start))
	}
	if c := f.clusters["new"]; c == nil || c.Tags[OwnerTag] != "me" {
		t.Fatalf("the half-made cluster %+v is not tagged as mine", c)
	}
	f.hold = false
	p.poll = time.Millisecond
	info, err := p.Ensure(t.Context(), cluster.Request{Ref: ref})
	if err != nil || info.Created || info.Owner != "me" {
		t.Fatalf("the next Ensure: %+v, %v", info, err)
	}
	if c := f.changed(); !slices.Contains(c, "CreateNodegroup new/general") {
		t.Errorf("the next Ensure did not finish the cluster: %q", c)
	}

	f.hold = true
	p.poll = time.Hour
	dctx, dcancel := context.WithCancel(t.Context())
	dcancel()
	if err := p.Delete(dctx, ref); !errors.Is(err, context.Canceled) {
		t.Errorf("Delete with a canceled context: %v, want Canceled", err)
	}
}

func TestCreateOptionsAreChecked(t *testing.T) {
	var oe *cluster.OptionsError
	_, err := New(Options{Region: "us-east-1", Create: true}, cluster.Settings{Owner: "me"}, aws.Config{})
	if !errors.As(err, &oe) || len(oe.Problems) != 2 {
		t.Errorf("create with no role or subnets: %v, want two problems", err)
	}
	o := Options{
		Region: "us-east-1", Create: true, RoleARN: "arn:aws:iam::000000000000:role/cluster",
		Subnets: []string{"subnet-a", "subnet-b"},
		NodeGroups: []NodeGroupOptions{
			{Name: "-bad", Max: 1},
			{Name: "ok", NodeRoleARN: "r", Min: 2, Desired: 1, Max: 1, Taints: []string{"key:Sometimes", "=v:NoSchedule"}},
			{Name: "ok", NodeRoleARN: "r", Max: 1},
		},
	}
	_, err = New(o, cluster.Settings{Owner: "me"}, aws.Config{})
	// -bad's name and role; ok's sizes and two taints; the second ok's name.
	if !errors.As(err, &oe) || len(oe.Problems) != 6 {
		t.Errorf("bad node groups: %v, want six problems", err)
	}
	o.NodeGroups = []NodeGroupOptions{{Name: "ok", NodeRoleARN: "r", Max: 1, Taints: []string{"gpu=true:NoSchedule"}}}
	if _, err := New(o, cluster.Settings{Owner: "me"}, aws.Config{}); err != nil {
		t.Errorf("good create options: %v", err)
	}
	// Without create the create fields are not read.
	if _, err := New(Options{Region: "us-east-1", NodeGroups: []NodeGroupOptions{{}}}, cluster.Settings{Owner: "me"},
		aws.Config{}); err != nil {
		t.Errorf("create fields without create: %v", err)
	}
}

// A taint parses back from the form Lookup reports it in.
func TestTaintsRoundTrip(t *testing.T) {
	for _, s := range []string{"gpu=true:NoSchedule", "spot:NoExecute", "a/b=c:PreferNoSchedule"} {
		got, err := parseTaint(s)
		if err != nil || taint(got) != s {
			t.Errorf("parseTaint(%q) = %s, %v", s, taint(got), err)
		}
	}
}
