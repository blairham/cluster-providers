// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package eks

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awseks "github.com/aws/aws-sdk-go-v2/service/eks"
	ekstypes "github.com/aws/aws-sdk-go-v2/service/eks/types"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/blairham/cluster-providers/cluster"
	"github.com/blairham/cluster-providers/internal/kubetest"
)

// fakeAPI stands in for the EKS API: clusters by name, each served by one
// fake API server. It keeps state: a cluster or node group that is CREATING
// is ACTIVE from the next time it is described, and one that is DELETING is
// gone from then, unless hold is set.
type fakeAPI struct {
	clusters map[string]*ekstypes.Cluster
	// nodeGroups are web's node groups, with their taints.
	nodeGroups map[string][]ekstypes.Taint
	// groups are the node groups CreateNodegroup made, by "cluster/name".
	groups map[string]*ekstypes.Nodegroup
	assocs map[string]*ekstypes.PodIdentityAssociation
	// server and ca are what a cluster CreateCluster makes answers with.
	server, ca string
	created    []*awseks.CreatePodIdentityAssociationInput
	deleted    []string
	// calls are the calls that change something, as "Op name".
	calls []string
	// clusterIns and groupIns are the inputs CreateCluster and
	// CreateNodegroup were given.
	clusterIns []*awseks.CreateClusterInput
	groupIns   []*awseks.CreateNodegroupInput
	agent      bool
	hold       bool
	mu         sync.Mutex
}

func notFound() error { return &ekstypes.ResourceNotFoundException{Message: aws.String("not found")} }

func (f *fakeAPI) record(op, name string) {
	f.calls = append(f.calls, op+" "+name)
}

// changed are the calls that changed something.
func (f *fakeAPI) changed() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.calls)
}

func (f *fakeAPI) DescribeCluster(
	_ context.Context,
	in *awseks.DescribeClusterInput,
	_ ...func(*awseks.Options),
) (*awseks.DescribeClusterOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	name := aws.ToString(in.Name)
	c, ok := f.clusters[name]
	if !ok {
		return nil, notFound()
	}
	out := *c
	if !f.hold {
		switch c.Status {
		case ekstypes.ClusterStatusCreating:
			c.Status = ekstypes.ClusterStatusActive
		case ekstypes.ClusterStatusDeleting:
			delete(f.clusters, name)
		}
	}
	return &awseks.DescribeClusterOutput{Cluster: &out}, nil
}

func (f *fakeAPI) CreateCluster(
	_ context.Context,
	in *awseks.CreateClusterInput,
	_ ...func(*awseks.Options),
) (*awseks.CreateClusterOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	name := aws.ToString(in.Name)
	f.record("CreateCluster", name)
	f.clusterIns = append(f.clusterIns, in)
	if _, ok := f.clusters[name]; ok {
		return nil, &ekstypes.ResourceInUseException{Message: aws.String("exists")}
	}
	version := aws.ToString(in.Version)
	if version == "" {
		version = "1.34"
	}
	f.clusters[name] = &ekstypes.Cluster{
		Name: in.Name, Arn: aws.String("arn:aws:eks:us-east-1:000000000000:cluster/" + name),
		Endpoint: aws.String(f.server), Status: ekstypes.ClusterStatusCreating,
		CertificateAuthority: &ekstypes.Certificate{Data: aws.String(f.ca)},
		PlatformVersion:      aws.String("eks.1"), Version: aws.String(version), Tags: maps.Clone(in.Tags),
	}
	return &awseks.CreateClusterOutput{Cluster: f.clusters[name]}, nil
}

func (f *fakeAPI) DeleteCluster(
	_ context.Context,
	in *awseks.DeleteClusterInput,
	_ ...func(*awseks.Options),
) (*awseks.DeleteClusterOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	name := aws.ToString(in.Name)
	f.record("DeleteCluster", name)
	c, ok := f.clusters[name]
	if !ok {
		return nil, notFound()
	}
	if len(f.groupNames(name)) > 0 {
		return nil, &ekstypes.ResourceInUseException{Message: aws.String("the cluster has node groups")}
	}
	c.Status = ekstypes.ClusterStatusDeleting
	return &awseks.DeleteClusterOutput{}, nil
}

func (f *fakeAPI) TagResource(
	_ context.Context,
	in *awseks.TagResourceInput,
	_ ...func(*awseks.Options),
) (*awseks.TagResourceOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for name, c := range f.clusters {
		if aws.ToString(c.Arn) == aws.ToString(in.ResourceArn) {
			f.record("TagResource", name)
			if c.Tags == nil {
				c.Tags = map[string]string{}
			}
			maps.Copy(c.Tags, in.Tags)
			return &awseks.TagResourceOutput{}, nil
		}
	}
	return nil, notFound()
}

// groupNames are the cluster's node groups; f.mu is held.
func (f *fakeAPI) groupNames(cluster string) []string {
	var names []string
	if cluster == "web" {
		names = slices.Collect(maps.Keys(f.nodeGroups))
	}
	for key := range f.groups {
		if c, n, _ := strings.Cut(key, "/"); c == cluster {
			names = append(names, n)
		}
	}
	return names
}

func (f *fakeAPI) ListNodegroups(
	_ context.Context,
	in *awseks.ListNodegroupsInput,
	_ ...func(*awseks.Options),
) (*awseks.ListNodegroupsOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return &awseks.ListNodegroupsOutput{Nodegroups: f.groupNames(aws.ToString(in.ClusterName))}, nil
}

func (f *fakeAPI) DescribeNodegroup(
	_ context.Context,
	in *awseks.DescribeNodegroupInput,
	_ ...func(*awseks.Options),
) (*awseks.DescribeNodegroupOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	key := aws.ToString(in.ClusterName) + "/" + aws.ToString(in.NodegroupName)
	if g, ok := f.groups[key]; ok {
		out := *g
		if !f.hold {
			switch g.Status {
			case ekstypes.NodegroupStatusCreating:
				g.Status = ekstypes.NodegroupStatusActive
			case ekstypes.NodegroupStatusDeleting:
				delete(f.groups, key)
			}
		}
		return &awseks.DescribeNodegroupOutput{Nodegroup: &out}, nil
	}
	taints, ok := f.nodeGroups[aws.ToString(in.NodegroupName)]
	if !ok || aws.ToString(in.ClusterName) != "web" {
		return nil, notFound()
	}
	return &awseks.DescribeNodegroupOutput{Nodegroup: &ekstypes.Nodegroup{
		NodegroupName: in.NodegroupName, Taints: taints, Status: ekstypes.NodegroupStatusActive,
	}}, nil
}

func (f *fakeAPI) CreateNodegroup(
	_ context.Context,
	in *awseks.CreateNodegroupInput,
	_ ...func(*awseks.Options),
) (*awseks.CreateNodegroupOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	key := aws.ToString(in.ClusterName) + "/" + aws.ToString(in.NodegroupName)
	f.record("CreateNodegroup", key)
	f.groupIns = append(f.groupIns, in)
	f.groups[key] = &ekstypes.Nodegroup{
		NodegroupName: in.NodegroupName, ClusterName: in.ClusterName, Taints: in.Taints,
		Labels: in.Labels, Tags: in.Tags, Status: ekstypes.NodegroupStatusCreating,
	}
	return &awseks.CreateNodegroupOutput{Nodegroup: f.groups[key]}, nil
}

func (f *fakeAPI) DeleteNodegroup(
	_ context.Context,
	in *awseks.DeleteNodegroupInput,
	_ ...func(*awseks.Options),
) (*awseks.DeleteNodegroupOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	key := aws.ToString(in.ClusterName) + "/" + aws.ToString(in.NodegroupName)
	f.record("DeleteNodegroup", key)
	if g, ok := f.groups[key]; ok {
		g.Status = ekstypes.NodegroupStatusDeleting
		return &awseks.DeleteNodegroupOutput{}, nil
	}
	if _, ok := f.nodeGroups[aws.ToString(in.NodegroupName)]; ok && aws.ToString(in.ClusterName) == "web" {
		delete(f.nodeGroups, aws.ToString(in.NodegroupName))
		return &awseks.DeleteNodegroupOutput{}, nil
	}
	return nil, notFound()
}

func (f *fakeAPI) CreateAddon(
	_ context.Context,
	in *awseks.CreateAddonInput,
	_ ...func(*awseks.Options),
) (*awseks.CreateAddonOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("CreateAddon", aws.ToString(in.ClusterName)+"/"+aws.ToString(in.AddonName))
	f.agent = true
	return &awseks.CreateAddonOutput{}, nil
}

func (f *fakeAPI) DescribeAddon(
	_ context.Context,
	in *awseks.DescribeAddonInput,
	_ ...func(*awseks.Options),
) (*awseks.DescribeAddonOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.agent || aws.ToString(in.AddonName) != podIdentityAgent {
		return nil, notFound()
	}
	return &awseks.DescribeAddonOutput{
		Addon: &ekstypes.Addon{AddonName: in.AddonName, Status: ekstypes.AddonStatusActive},
	}, nil
}

func (f *fakeAPI) CreatePodIdentityAssociation(
	_ context.Context,
	in *awseks.CreatePodIdentityAssociationInput,
	_ ...func(*awseks.Options),
) (*awseks.CreatePodIdentityAssociationOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.created = append(f.created, in)
	id := fmt.Sprintf("a-%d", len(f.assocs)+1)
	f.assocs[id] = &ekstypes.PodIdentityAssociation{
		AssociationId: aws.String(id), Namespace: in.Namespace, ServiceAccount: in.ServiceAccount,
		RoleArn: in.RoleArn, Tags: in.Tags,
	}
	return &awseks.CreatePodIdentityAssociationOutput{Association: f.assocs[id]}, nil
}

func (f *fakeAPI) ListPodIdentityAssociations(
	_ context.Context,
	in *awseks.ListPodIdentityAssociationsInput,
	_ ...func(*awseks.Options),
) (*awseks.ListPodIdentityAssociationsOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []ekstypes.PodIdentityAssociationSummary
	for _, a := range f.assocs {
		if in.Namespace != nil && (aws.ToString(a.Namespace) != aws.ToString(in.Namespace) ||
			aws.ToString(a.ServiceAccount) != aws.ToString(in.ServiceAccount)) {
			continue
		}
		out = append(out, ekstypes.PodIdentityAssociationSummary{
			AssociationId: a.AssociationId, Namespace: a.Namespace, ServiceAccount: a.ServiceAccount,
		})
	}
	return &awseks.ListPodIdentityAssociationsOutput{Associations: out}, nil
}

func (f *fakeAPI) DescribePodIdentityAssociation(
	_ context.Context,
	in *awseks.DescribePodIdentityAssociationInput,
	_ ...func(*awseks.Options),
) (*awseks.DescribePodIdentityAssociationOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	a, ok := f.assocs[aws.ToString(in.AssociationId)]
	if !ok {
		return nil, notFound()
	}
	return &awseks.DescribePodIdentityAssociationOutput{Association: a}, nil
}

func (f *fakeAPI) DeletePodIdentityAssociation(
	_ context.Context,
	in *awseks.DeletePodIdentityAssociationInput,
	_ ...func(*awseks.Options),
) (*awseks.DeletePodIdentityAssociationOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.assocs, aws.ToString(in.AssociationId))
	f.deleted = append(f.deleted, aws.ToString(in.AssociationId))
	return &awseks.DeletePodIdentityAssociationOutput{}, nil
}

// setup returns a provider for region us-east-1 with one ACTIVE cluster,
// "web", whose tokens are counted.
func setup(t *testing.T) (*provider, *fakeAPI, *int) {
	t.Helper()
	return setupWith(t, "")
}

// setupWith is setup with the cluster's NodeList, when nodes is not empty,
// and more of the API server's answers.
func setupWith(t *testing.T, nodes string, more ...kubetest.Routes) (*provider, *fakeAPI, *int) {
	t.Helper()
	stray := t.TempDir()
	t.Setenv("HOME", stray)
	t.Setenv("KUBECONFIG", filepath.Join(stray, "config"))
	t.Setenv("AWS_ACCESS_KEY_ID", "stray")
	t.Setenv("AWS_REGION", "stray-region-1")
	routes := kubetest.DefaultRoutes("uid-eks")
	if nodes != "" {
		routes["/api/v1/nodes"] = nodes
	}
	for _, m := range more {
		maps.Copy(routes, m)
	}
	srv := kubetest.Start(t, routes)
	f := &fakeAPI{
		server: srv.URL, ca: base64.StdEncoding.EncodeToString(srv.CAPEM()),
		groups: map[string]*ekstypes.Nodegroup{},
		clusters: map[string]*ekstypes.Cluster{"web": {
			Name: aws.String("web"), Arn: aws.String("arn:aws:eks:us-east-1:000000000000:cluster/web"),
			Endpoint: aws.String(srv.URL), Status: ekstypes.ClusterStatusActive,
			CertificateAuthority: &ekstypes.Certificate{Data: aws.String(base64.StdEncoding.EncodeToString(srv.CAPEM()))},
			PlatformVersion:      aws.String("eks.1"),
		}},
		nodeGroups: map[string][]ekstypes.Taint{
			"general": nil,
			"gpu":     {{Key: aws.String("gpu"), Value: aws.String("true"), Effect: ekstypes.TaintEffectNoSchedule}},
		},
		assocs: map[string]*ekstypes.PodIdentityAssociation{},
		agent:  true,
	}
	n := 0
	token := func(_ context.Context, name string) (string, error) {
		n++
		return fmt.Sprintf("token-%s-%d", name, n), nil
	}
	p := newProvider(Options{Region: "us-east-1"}, cluster.Settings{Owner: "me"}, f, token)
	p.poll = time.Millisecond
	return p, f, &n
}

func TestOptionsAreChecked(t *testing.T) {
	var oe *cluster.OptionsError
	if _, err := New(Options{}, cluster.Settings{Owner: "me"}, aws.Config{}); !errors.As(err, &oe) {
		t.Errorf("New with no region: %v, want an OptionsError", err)
	}
	if _, err := New(Options{Region: "us-east-1"}, cluster.Settings{}, aws.Config{}); !errors.Is(err, cluster.ErrNoOwner) {
		t.Errorf("New with no owner: %v, want ErrNoOwner", err)
	}
	if _, err := New(Options{Region: "us-east-1"}, cluster.Settings{Owner: "me"}, aws.Config{}); err != nil {
		t.Errorf("New: %v", err)
	}
	if _, err := Driver(
		nil,
	).Open(t.Context(), &Options{Region: "us-east-1"}, cluster.Settings{Owner: "me"}); !errors.As(
		err,
		&oe,
	) {
		t.Errorf("a driver with no loader: %v, want an OptionsError", err)
	}
	if _, err := Driver(nil).Open(t.Context(), "us-east-1", cluster.Settings{Owner: "me"}); !errors.As(err, &oe) {
		t.Errorf("options of the wrong type: %v, want an OptionsError", err)
	}
}

// The driver hands its loader the options' region and profile; the library
// itself never loads configuration.
func TestTheDriverLoadsThroughItsLoader(t *testing.T) {
	var got []string
	load := func(_ context.Context, region, profile string) (aws.Config, error) {
		got = append(got, region, profile)
		return aws.Config{}, nil
	}
	if _, err := Driver(
		load,
	).Open(t.Context(), &Options{Region: "eu-west-1", Profile: "dev"}, cluster.Settings{Owner: "me"}); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got, []string{"eu-west-1", "dev"}) {
		t.Errorf("the loader was asked for %q, want eu-west-1 and dev", got)
	}
	boom := errors.New("no credentials")
	if _, err := Driver(func(context.Context, string, string) (aws.Config, error) { return aws.Config{}, boom }).
		Open(t.Context(), &Options{Region: "eu-west-1"}, cluster.Settings{Owner: "me"}); !errors.Is(err, boom) {
		t.Errorf("a failing loader: %v, want its error", err)
	}
}

func TestLookupReadsTheClusterAndWhatItOffers(t *testing.T) {
	p, _, _ := setup(t)
	info, err := p.Lookup(t.Context(), cluster.Ref{Name: "web"})
	if err != nil {
		t.Fatal(err)
	}
	if info.Provider != "eks" || info.ID != "uid-eks" || info.Owner != "" || info.Created {
		t.Errorf("info = %+v", info)
	}
	c := info.Capabilities
	if c.LoadBalancer != cluster.LoadBalancerProvided || c.IngressClass != "nginx" ||
		c.DefaultStorageClass != "standard" ||
		!slices.Equal(c.Zones, []string{"zone-a", "zone-b"}) {
		t.Errorf("capabilities = %+v", c)
	}
	if w := c.WorkloadIdentity; w == nil || w.Request != cluster.IdentityByAssociation || w.FailMode != cluster.FailOpen {
		t.Errorf("workload identity = %+v, want by association, failing open", w)
	}
	want := []cluster.NodeGroup{
		{Name: "general", Labels: map[string]string{"eks.amazonaws.com/nodegroup": "general"}},
		{
			Name:   "gpu",
			Labels: map[string]string{"eks.amazonaws.com/nodegroup": "gpu"},
			Taints: []string{"gpu=true:NoSchedule"},
		},
	}
	if fmt.Sprint(c.NodeGroups) != fmt.Sprint(want) {
		t.Errorf("node groups = %+v, want %+v", c.NodeGroups, want)
	}
	if err := c.Validate(); err != nil {
		t.Error(err)
	}
}

func TestWithoutTheAgentNoIdentityIsOffered(t *testing.T) {
	p, f, _ := setup(t)
	f.agent = false
	info, err := p.Lookup(t.Context(), cluster.Ref{Name: "web"})
	if err != nil || info.Capabilities.WorkloadIdentity != nil {
		t.Fatalf("Lookup without the agent: %+v, %v", info, err)
	}
	g := cluster.Grant{Namespace: "default", ServiceAccount: "app", Role: "arn:aws:iam::000000000000:role/app"}
	if err := p.Grant(t.Context(), cluster.Ref{Name: "web"}, g); !errors.Is(err, cluster.ErrUnsupported) {
		t.Errorf("Grant without the agent: %v, want ErrUnsupported", err)
	}
}

func TestItAttachesAndNeverCreatesOrDeletes(t *testing.T) {
	p, f, _ := setup(t)
	if _, err := p.Lookup(t.Context(), cluster.Ref{Name: "gone"}); !errors.Is(err, cluster.ErrNotFound) {
		t.Errorf("Lookup of a missing cluster: %v, want ErrNotFound", err)
	}
	if _, err := p.Ensure(
		t.Context(),
		cluster.Request{Ref: cluster.Ref{Name: "gone"}},
	); !errors.Is(
		err,
		cluster.ErrUnsupported,
	) {
		t.Errorf("Ensure of a missing cluster: %v, want ErrUnsupported", err)
	}
	if info, err := p.Ensure(t.Context(), cluster.Request{Ref: cluster.Ref{Name: "web"}}); err != nil || info.Created {
		t.Errorf("Ensure of an existing cluster: %+v, %v", info, err)
	}
	if err := p.Delete(t.Context(), cluster.Ref{Name: "web"}); !errors.Is(err, cluster.ErrNotOwned) {
		t.Errorf("Delete: %v, want ErrNotOwned", err)
	}
	if err := p.Delete(t.Context(), cluster.Ref{Name: "gone"}); err != nil {
		t.Errorf("Delete of a missing cluster: %v", err)
	}
	f.clusters["web"].Status = ekstypes.ClusterStatusCreating
	if _, err := p.Lookup(t.Context(), cluster.Ref{Name: "web"}); err == nil || errors.Is(err, cluster.ErrNotFound) {
		t.Errorf("Lookup of a CREATING cluster: %v, want an error that is not ErrNotFound", err)
	}
	var oe *cluster.OptionsError
	if _, err := p.Lookup(t.Context(), cluster.Ref{Name: "-web"}); !errors.As(err, &oe) {
		t.Errorf("Lookup of a name EKS refuses: %v, want an OptionsError", err)
	}
}

// A session's kubeconfig reaches the cluster with its CA verified, and is
// minted with a new token each time it is handed out.
func TestASessionMintsAFreshToken(t *testing.T) {
	p, _, n := setup(t)
	s, err := p.Open(t.Context(), cluster.Ref{Name: "web"})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	tokens := make([]string, 0, 2)
	for range 2 {
		kc, kerr := s.Kubeconfig(t.Context())
		if kerr != nil {
			t.Fatal(kerr)
		}
		cfg, lerr := clientcmd.Load(kc)
		if lerr != nil {
			t.Fatal(lerr)
		}
		cl := cfg.Clusters["web"]
		if cfg.CurrentContext != "web" || cl == nil || len(cl.CertificateAuthorityData) == 0 || cl.InsecureSkipTLSVerify {
			t.Errorf("kubeconfig = %s", kc)
		}
		tokens = append(tokens, cfg.AuthInfos["web"].Token)
	}
	if tokens[0] == tokens[1] || *n < 3 {
		t.Errorf("tokens %q from %d minted: want a new one per kubeconfig", tokens, *n)
	}
	if _, err := cluster.RESTConfig(t.Context(), s); err != nil {
		t.Errorf("RESTConfig: %v", err)
	}
}

func TestAClusterWithoutACAIsRefused(t *testing.T) {
	p, f, _ := setup(t)
	f.clusters["web"].CertificateAuthority = nil
	if _, err := p.Lookup(t.Context(), cluster.Ref{Name: "web"}); err == nil {
		t.Error("a cluster with no certificate authority was reached")
	}
}

func TestGrantsArePodIdentityAssociations(t *testing.T) {
	p, f, _ := setup(t)
	ref := cluster.Ref{Name: "web"}
	g := cluster.Grant{Namespace: "default", ServiceAccount: "app", Role: "arn:aws:iam::000000000000:role/app"}
	for range 2 {
		if err := p.Grant(t.Context(), ref, g); err != nil {
			t.Fatal(err)
		}
	}
	if len(f.created) != 1 || f.created[0].Tags[OwnerTag] != "me" || aws.ToString(f.created[0].RoleArn) != g.Role {
		t.Fatalf("created %+v, want one association tagged with the owner", f.created)
	}
	if gs, err := p.Grants(t.Context(), ref); err != nil || !slices.Equal(gs, []cluster.Grant{g}) {
		t.Errorf("Grants = %+v, %v", gs, err)
	}
	other := g
	other.Role = "arn:aws:iam::000000000000:role/other"
	if err := p.Grant(t.Context(), ref, other); err == nil || !strings.Contains(err.Error(), "revoke it first") {
		t.Errorf("a second role for the ServiceAccount: %v, want refused", err)
	}
	if err := p.Revoke(t.Context(), ref, other); err != nil || len(f.deleted) != 0 {
		t.Errorf("revoking a role it does not have: %v, deleted %q", err, f.deleted)
	}

	// An association someone else made is listed, but never removed.
	theirs := cluster.Grant{Namespace: "ops", ServiceAccount: "agent", Role: "arn:aws:iam::000000000000:role/ops"}
	f.assocs["a-theirs"] = &ekstypes.PodIdentityAssociation{
		AssociationId: aws.String("a-theirs"), Namespace: aws.String("ops"), ServiceAccount: aws.String("agent"),
		RoleArn: aws.String(theirs.Role), Tags: map[string]string{OwnerTag: "someone-else"},
	}
	if gs, _ := p.Grants(t.Context(), ref); !slices.Contains(gs, theirs) {
		t.Errorf("Grants = %+v, want theirs listed too", gs)
	}
	var no *cluster.NotOwnedError
	if err := p.Revoke(t.Context(), ref, theirs); !errors.As(err, &no) || no.Owner != "someone-else" {
		t.Errorf("revoking another owner's association: %v, want NotOwnedError", err)
	}
	if err := p.Revoke(t.Context(), ref, g); err != nil || !slices.Equal(f.deleted, []string{"a-1"}) {
		t.Errorf("Revoke: %v, deleted %q", err, f.deleted)
	}
	var oe *cluster.OptionsError
	if err := p.Grant(
		t.Context(),
		ref,
		cluster.Grant{Namespace: "default"},
	); !errors.As(err, &oe) ||
		len(oe.Problems) != 2 {
		t.Errorf("an incomplete grant: %v, want two problems", err)
	}
}

// A token is a presigned STS GetCallerIdentity for the cluster, valid for
// a minute, with the cluster's name among the signed headers. Presigning is
// local, so the static credentials here never leave the process.
func TestATokenIsAPresignedCallerIdentityForTheCluster(t *testing.T) {
	creds := aws.CredentialsProviderFunc(func(context.Context) (aws.Credentials, error) {
		return aws.Credentials{AccessKeyID: "AKIDEXAMPLE", SecretAccessKey: "secret"}, nil
	})
	tok, err := stsToken(aws.Config{Region: "eu-west-1", Credentials: creds})(t.Context(), "web")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(tok, tokenPrefix))
	if !strings.HasPrefix(tok, tokenPrefix) || err != nil {
		t.Fatalf("token %q: %v", tok, err)
	}
	u, err := url.Parse(string(raw))
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	if u.Host != "sts.eu-west-1.amazonaws.com" || q.Get("Action") != "GetCallerIdentity" ||
		q.Get("X-Amz-Signature") == "" || q.Get("X-Amz-Expires") != "60" ||
		!slices.Contains(strings.Split(q.Get("X-Amz-SignedHeaders"), ";"), clusterHeader) {
		t.Errorf("presigned URL %s", u)
	}
}

// nodeList is a NodeList of nodes with the given compute-type labels, each
// a Linux node; "" leaves the label off, as on a plain EC2 node.
func nodeList(computeTypes ...string) string {
	items := make([]string, 0, len(computeTypes))
	for i, ct := range computeTypes {
		labels := `"kubernetes.io/os":"linux","topology.kubernetes.io/zone":"zone-a"`
		if ct != "" {
			labels += `,"` + computeTypeLabel + `":"` + ct + `"`
		}
		items = append(items, fmt.Sprintf(`{"metadata":{"name":"node-%d","labels":{%s}}}`, i, labels))
	}
	return `{"kind":"NodeList","apiVersion":"v1","items":[` + strings.Join(items, ",") + `]}`
}

// Pod Identity reaches only pods on Linux EC2 nodes: a cluster whose pods all
// run on Fargate (or hybrid nodes) offers no workload identity, even with the
// agent installed, and refuses a grant; a managed node group or a plain EC2
// node is enough; Auto Mode needs no agent add-on.
func TestWorkloadIdentityIsOfferedOnlyWherePodsCanUseIt(t *testing.T) {
	g := cluster.Grant{Namespace: "default", ServiceAccount: "app", Role: "arn:aws:iam::000000000000:role/app"}
	for _, tc := range []struct {
		name       string
		nodes      string
		nodeGroups bool
		agent      bool
		autoMode   bool
		want       bool
	}{
		{name: "all Fargate, with the agent", nodes: nodeList("fargate", "fargate"), agent: true},
		{name: "Fargate and hybrid, with the agent", nodes: nodeList("fargate", "hybrid"), agent: true},
		{name: "a plain EC2 node beside Fargate", nodes: nodeList("fargate", ""), agent: true, want: true},
		{name: "a managed node group, no nodes yet", nodes: nodeList(), nodeGroups: true, agent: true, want: true},
		{name: "EC2 nodes without the agent", nodes: nodeList(""), nodeGroups: true},
		{name: "Auto Mode without the add-on", nodes: nodeList("auto"), autoMode: true, want: true},
		{name: "Auto Mode with no nodes yet", nodes: nodeList(), autoMode: true, want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, f, _ := setupWith(t, tc.nodes)
			if !tc.nodeGroups {
				f.nodeGroups = map[string][]ekstypes.Taint{}
			}
			f.agent = tc.agent
			if tc.autoMode {
				f.clusters["web"].ComputeConfig = &ekstypes.ComputeConfigResponse{Enabled: aws.Bool(true)}
			}
			info, err := p.Lookup(t.Context(), cluster.Ref{Name: "web"})
			if err != nil {
				t.Fatal(err)
			}
			if got := info.Capabilities.WorkloadIdentity != nil; got != tc.want {
				t.Errorf("workload identity offered: %v, want %v", got, tc.want)
			}
			err = p.Grant(t.Context(), cluster.Ref{Name: "web"}, g)
			if tc.want && err != nil {
				t.Errorf("Grant: %v", err)
			}
			if !tc.want && !errors.Is(err, cluster.ErrUnsupported) {
				t.Errorf("Grant where no pod can use it: %v, want ErrUnsupported", err)
			}
		})
	}
}

// Fargate profiles are not node groups: only managed node groups are, so an
// all-Fargate cluster reports none.
func TestFargateProfilesAreNotNodeGroups(t *testing.T) {
	p, f, _ := setupWith(t, nodeList("fargate"))
	f.nodeGroups = map[string][]ekstypes.Taint{}
	info, err := p.Lookup(t.Context(), cluster.Ref{Name: "web"})
	if err != nil || len(info.Capabilities.NodeGroups) != 0 {
		t.Errorf("node groups = %+v, %v; want none", info.Capabilities.NodeGroups, err)
	}
}

// pools answers the API server's NodePool list with the given NodePools, as
// JSON objects.
func pools(items ...string) kubetest.Routes {
	return kubetest.Routes{
		"/apis/karpenter.sh/v1/nodepools": `{"kind":"NodePoolList","apiVersion":"karpenter.sh/v1","items":[` +
			strings.Join(items, ",") + `]}`,
	}
}

// pool is a NodePool with the given spec.template.spec, as JSON.
func pool(name, spec string) string {
	return `{"apiVersion":"karpenter.sh/v1","kind":"NodePool","metadata":{"name":"` + name +
		`"},"spec":{"template":{"spec":` + spec + `}}}`
}

// Karpenter's NodePools are node groups, placed by the label Karpenter puts
// on their nodes, with the taints their nodes carry; a pool named like a
// managed node group is left out, since names are unique.
func TestKarpenterNodePoolsAreNodeGroups(t *testing.T) {
	p, _, _ := setupWith(t, "", pools(
		pool(
			"batch",
			`{"taints":[{"key":"example.dev/plane","value":"batch","effect":"NoSchedule"},{"key":"spot","effect":"NoExecute"}]}`,
		),
		pool("general", `{}`),
		pool("ng", `{}`),
	))
	info, err := p.Lookup(t.Context(), cluster.Ref{Name: "web"})
	if err != nil {
		t.Fatal(err)
	}
	if err := info.Capabilities.Validate(); err != nil {
		t.Errorf("Validate: %v", err)
	}
	names := make([]string, 0, len(info.Capabilities.NodeGroups))
	for _, g := range info.Capabilities.NodeGroups {
		names = append(names, g.Name)
	}
	// The fake has managed node groups general and gpu; the NodePool
	// named general is left out.
	if want := []string{"general", "gpu", "batch", "ng"}; !slices.Equal(names, want) {
		t.Fatalf("node groups %v, want %v", names, want)
	}
	if l := info.Capabilities.NodeGroups[0].Labels; l["eks.amazonaws.com/nodegroup"] != "general" {
		t.Errorf("general is not the managed node group: labels %v", l)
	}
	batch := info.Capabilities.NodeGroups[2]
	if batch.Labels[nodePoolLabel] != "batch" {
		t.Errorf("batch's labels %v, want %s=batch", batch.Labels, nodePoolLabel)
	}
	if want := []string{"example.dev/plane=batch:NoSchedule", "spot:NoExecute"}; !slices.Equal(batch.Taints, want) {
		t.Errorf("batch's taints %v, want %v", batch.Taints, want)
	}
}

// A Karpenter NodePool that may make Linux nodes is enough for workload
// identity even with no node up, as a managed node group is: Karpenter
// launches one for the pod. A Windows-only pool is not.
func TestKarpenterPoolsOfferIdentityWithNoNodes(t *testing.T) {
	g := cluster.Grant{Namespace: "default", ServiceAccount: "app", Role: "arn:aws:iam::000000000000:role/app"}
	for _, tc := range []struct {
		name string
		spec string
		want bool
	}{
		{name: "an unrestricted pool", spec: `{}`, want: true},
		{name: "a Linux pool", spec: `{"requirements":[{"key":"kubernetes.io/os","operator":"In","values":["linux"]}]}`, want: true},
		{name: "a Windows pool", spec: `{"requirements":[{"key":"kubernetes.io/os","operator":"In","values":["windows"]}]}`},
		{name: "a pool that is not Linux", spec: `{"requirements":[{"key":"kubernetes.io/os","operator":"NotIn","values":["linux"]}]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, f, _ := setupWith(t, nodeList("fargate"), pools(pool("general", tc.spec)))
			f.nodeGroups = map[string][]ekstypes.Taint{}
			f.agent = true
			info, err := p.Lookup(t.Context(), cluster.Ref{Name: "web"})
			if err != nil {
				t.Fatal(err)
			}
			if got := info.Capabilities.WorkloadIdentity != nil; got != tc.want {
				t.Errorf("workload identity offered: %v, want %v", got, tc.want)
			}
			err = p.Grant(t.Context(), cluster.Ref{Name: "web"}, g)
			if tc.want != (err == nil) {
				t.Errorf("Grant: %v, want an error %v", err, !tc.want)
			}
		})
	}
}
