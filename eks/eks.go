// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package eks is the provider for EKS clusters. A [cluster.Ref]'s Name is
// the EKS cluster's name.
//
// By default it only attaches: Ensure returns a cluster that exists, as it
// is, and a [*cluster.UnsupportedError] for one that does not. With
// [Options.Create], Ensure creates a missing cluster through the EKS API,
// tagged with the caller's [cluster.Settings.Owner] under [OwnerTag], waits
// for it to be ACTIVE, creates its managed node groups ([NodeGroupOptions],
// tagged the same) and waits for them, and with [Options.PodIdentity]
// installs the Pod Identity agent add-on. A cluster without the caller's tag
// is then a [*cluster.NotOwnedError] unless the request adopts it, which
// tags it and adds nothing. The tag is on the cluster from its first call,
// so a canceled Ensure leaves a cluster that is the caller's: the next
// Ensure finishes it, and Delete removes it.
//
// Delete removes only a cluster carrying the caller's tag, deleting its node
// groups first and waiting until each is gone; any other cluster is a
// [*cluster.NotOwnedError] and is never touched. A missing cluster is not an
// error. [Planner] reports, read-only, what Ensure would create.
//
// The cluster is found through the EKS API, and reached with a token the
// provider makes from the caller's AWS credentials, as the EKS API server
// expects: no kubeconfig is read and none is written. A session mints a new
// kubeconfig, with a new token, each time it hands one out, since a token
// lasts minutes.
//
// Workload identities are real EKS Pod Identity associations ([Provider.Grant]),
// tagged with the caller's [cluster.Settings.Owner]; Revoke removes only an
// association that carries it. Pod Identity reaches only pods on Linux EC2
// nodes, never pods on Fargate, and needs its agent add-on unless the cluster
// runs EKS Auto Mode. A cluster is said to offer workload identity, and Grant
// accepts, only when both hold: the agent (or Auto Mode), and somewhere for a
// pod to land on a Linux EC2 node: a node up now, a managed node group, or a
// Karpenter NodePool that may make Linux nodes (either may have none up yet).
//
// [cluster.Capabilities.NodeGroups] are the managed node groups, then the
// Karpenter NodePools, by the label Karpenter puts on their nodes; a NodePool
// named like a managed node group is left out. Fargate profiles are not among
// them, on purpose: a node group is placed by its nodes' labels, while Fargate
// places a pod by its profile's namespace and pod-label selectors, and a pod
// that targets Fargate nodes by label alone is never scheduled.
//
// The library never touches the process: it never loads AWS configuration
// itself, since the SDK's loader reads the environment and the home
// directory. The caller gives it an [aws.Config] ([New]), or the program
// registering the driver gives it a [LoadConfig] ([Driver]) that may.
package eks

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awseks "github.com/aws/aws-sdk-go-v2/service/eks"
	ekstypes "github.com/aws/aws-sdk-go-v2/service/eks/types"
	"github.com/blairham/stack-spec/engine"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"

	"github.com/blairham/cluster-providers/cluster"
	"github.com/blairham/cluster-providers/internal/kube"
	"github.com/blairham/cluster-providers/internal/session"
)

// Name returns the provider's registered name: "eks".
func Name() string { return "eks" }

// Options choose the AWS region and credentials and, when Create is set,
// the cluster Ensure creates. The fields after Profile are read only when
// Create is set.
type Options struct {
	// Region is the AWS region the clusters are in. Required.
	Region string `yaml:"region" long:"region" value-name:"REGION" description:"AWS region of the EKS clusters"`
	// Profile names the credentials to use, for the [LoadConfig] the
	// driver was given. Empty means its default.
	Profile string `yaml:"profile" long:"profile" value-name:"NAME" description:"AWS profile to use"`
	// Version is the Kubernetes version of a cluster Ensure creates, such
	// as "1.34". Empty means EKS's default.
	Version string `yaml:"version" long:"version" value-name:"VERSION" description:"Kubernetes version of a created cluster"`
	// RoleARN is the IAM role the EKS control plane of a created cluster
	// assumes. Required with Create.
	RoleARN string `yaml:"roleARN" long:"role-arn" value-name:"ARN" description:"IAM role of a created cluster's control plane"`
	// Subnets are the VPC subnets of a created cluster and its node groups,
	// at least two, in different availability zones. Required with Create.
	Subnets []string `yaml:"subnets" long:"subnet" value-name:"ID" description:"subnet of a created cluster (repeat for each)"`
	// SecurityGroups are security groups for the network interfaces EKS
	// makes for a created cluster's control plane. Optional.
	SecurityGroups []string `yaml:"securityGroups" long:"security-group" value-name:"ID" description:"security group of a created cluster (repeat for each)"`
	// NodeGroups are the managed node groups Ensure creates with a cluster.
	NodeGroups []NodeGroupOptions `yaml:"nodeGroups"`
	// Create lets Ensure create a missing cluster, its node groups and, with
	// PodIdentity, the Pod Identity agent, all tagged with the caller's
	// owner. Without it the provider only attaches.
	Create bool `yaml:"create" long:"create" description:"create a missing cluster"`
	// PodIdentity installs the Pod Identity agent add-on on a created
	// cluster, so grants can work there.
	PodIdentity bool `yaml:"podIdentity" long:"pod-identity" description:"install the Pod Identity agent on a created cluster"`
}

// NodeGroupOptions are one managed node group of a created cluster. Its
// nodes run in the cluster's subnets.
type NodeGroupOptions struct {
	// Labels are Kubernetes labels for the group's nodes.
	Labels map[string]string `yaml:"labels"`
	// Name is the node group's name. Required.
	Name string `yaml:"name"`
	// NodeRoleARN is the IAM role the group's nodes assume. Required.
	NodeRoleARN string `yaml:"nodeRoleARN"`
	// InstanceTypes are the EC2 instance types of the group's nodes. Empty
	// means EKS's default.
	InstanceTypes []string `yaml:"instanceTypes"`
	// Taints are taints for the group's nodes, each "key[=value]:Effect"
	// with Effect NoSchedule, NoExecute or PreferNoSchedule.
	Taints []string `yaml:"taints"`
	// Min, Max and Desired size the group: 0 <= Min <= Desired <= Max, and
	// Max at least 1.
	Min     int32 `yaml:"min"`
	Max     int32 `yaml:"max"`
	Desired int32 `yaml:"desired"`
}

// LoadConfig returns the AWS configuration for a region and a profile. The
// program that registers the driver supplies it, and may read the
// environment and the shared configuration files there, as the SDK's own
// loader does; the library never does.
type LoadConfig func(ctx context.Context, region, profile string) (aws.Config, error)

// Driver returns the driver that registers the provider. load makes the AWS
// configuration from the options; it is required.
func Driver(load LoadConfig) cluster.Driver { return driver{load: load} }

type driver struct{ load LoadConfig }

func (driver) Name() string { return Name() }
func (driver) Options() any { return &Options{} }

func (d driver) Open(ctx context.Context, options any, s cluster.Settings) (cluster.Provider, error) {
	o, ok := options.(*Options)
	if !ok || o == nil {
		return nil, &cluster.OptionsError{
			Provider: Name(),
			Problems: []string{fmt.Sprintf("options are %T, want *eks.Options", options)},
		}
	}
	if err := check(*o, s); err != nil {
		return nil, err
	}
	if d.load == nil {
		return nil, &cluster.OptionsError{
			Provider: Name(),
			Problems: []string{"the driver was given no way to load AWS configuration"},
		}
	}
	cfg, err := d.load(ctx, o.Region, o.Profile)
	if err != nil {
		return nil, fmt.Errorf("eks: loading AWS configuration: %w", err)
	}
	return New(*o, s, cfg)
}

// New returns the provider for the clusters in o's region, reached with
// cfg's credentials. o.Profile is not used: cfg already holds credentials.
func New(o Options, s cluster.Settings, cfg aws.Config) (cluster.Provider, error) {
	if err := check(o, s); err != nil {
		return nil, err
	}
	cfg = cfg.Copy()
	cfg.Region = o.Region
	return newProvider(o, s, awseks.NewFromConfig(cfg), stsToken(cfg)), nil
}

func check(o Options, s cluster.Settings) error {
	if err := s.Validate(); err != nil {
		return err
	}
	var problems []string
	if o.Region == "" {
		problems = append(problems, "region: none was named")
	}
	if o.Create {
		problems = append(problems, checkCreate(o)...)
	}
	if problems != nil {
		return &cluster.OptionsError{Provider: Name(), Problems: problems}
	}
	return nil
}

// api is the part of the EKS API the provider calls; *eks.Client has it.
type api interface {
	DescribeCluster(
		context.Context,
		*awseks.DescribeClusterInput,
		...func(*awseks.Options),
	) (*awseks.DescribeClusterOutput, error)
	ListNodegroups(
		context.Context,
		*awseks.ListNodegroupsInput,
		...func(*awseks.Options),
	) (*awseks.ListNodegroupsOutput, error)
	DescribeNodegroup(
		context.Context,
		*awseks.DescribeNodegroupInput,
		...func(*awseks.Options),
	) (*awseks.DescribeNodegroupOutput, error)
	DescribeAddon(
		context.Context,
		*awseks.DescribeAddonInput,
		...func(*awseks.Options),
	) (*awseks.DescribeAddonOutput, error)
	CreatePodIdentityAssociation(
		context.Context,
		*awseks.CreatePodIdentityAssociationInput,
		...func(*awseks.Options),
	) (*awseks.CreatePodIdentityAssociationOutput, error)
	ListPodIdentityAssociations(
		context.Context,
		*awseks.ListPodIdentityAssociationsInput,
		...func(*awseks.Options),
	) (*awseks.ListPodIdentityAssociationsOutput, error)
	DescribePodIdentityAssociation(
		context.Context,
		*awseks.DescribePodIdentityAssociationInput,
		...func(*awseks.Options),
	) (*awseks.DescribePodIdentityAssociationOutput, error)
	DeletePodIdentityAssociation(
		context.Context,
		*awseks.DeletePodIdentityAssociationInput,
		...func(*awseks.Options),
	) (*awseks.DeletePodIdentityAssociationOutput, error)
	CreateCluster(
		context.Context,
		*awseks.CreateClusterInput,
		...func(*awseks.Options),
	) (*awseks.CreateClusterOutput, error)
	DeleteCluster(
		context.Context,
		*awseks.DeleteClusterInput,
		...func(*awseks.Options),
	) (*awseks.DeleteClusterOutput, error)
	CreateNodegroup(
		context.Context,
		*awseks.CreateNodegroupInput,
		...func(*awseks.Options),
	) (*awseks.CreateNodegroupOutput, error)
	DeleteNodegroup(
		context.Context,
		*awseks.DeleteNodegroupInput,
		...func(*awseks.Options),
	) (*awseks.DeleteNodegroupOutput, error)
	CreateAddon(
		context.Context,
		*awseks.CreateAddonInput,
		...func(*awseks.Options),
	) (*awseks.CreateAddonOutput, error)
	TagResource(
		context.Context,
		*awseks.TagResourceInput,
		...func(*awseks.Options),
	) (*awseks.TagResourceOutput, error)
}

// tokenFunc makes a token the named cluster's API server accepts.
type tokenFunc func(ctx context.Context, cluster string) (string, error)

type provider struct {
	api      api
	token    tokenFunc
	settings cluster.Settings
	opts     Options
	// poll is how often a wait asks EKS again.
	poll time.Duration
}

// defaultPoll is how often a wait for a cluster or a node group asks EKS
// again: creating either takes minutes.
const defaultPoll = 15 * time.Second

func newProvider(o Options, s cluster.Settings, a api, token tokenFunc) *provider {
	return &provider{api: a, token: token, settings: s, opts: o, poll: defaultPoll}
}

func (*provider) Name() string { return Name() }

// podIdentityAgent is the EKS add-on that hands associated pods their
// credentials: without it an association gives a pod nothing.
const podIdentityAgent = "eks-pod-identity-agent"

// validName is an EKS cluster name.
var validName = regexp.MustCompile(`^[0-9A-Za-z][0-9A-Za-z_-]{0,99}$`)

func checkName(ref cluster.Ref) error {
	if !validName.MatchString(ref.Name) {
		return &cluster.OptionsError{Provider: Name(), Problems: []string{
			fmt.Sprintf("cluster name %q: want 1 to 100 letters, digits, '-' or '_', starting with a letter or digit", ref.Name),
		}}
	}
	return nil
}

// describe returns the cluster when it is ACTIVE, or a
// *cluster.NotFoundError.
func (p *provider) describe(ctx context.Context, ref cluster.Ref) (*ekstypes.Cluster, error) {
	c, err := p.describeAny(ctx, ref)
	if err != nil {
		return nil, err
	}
	if c.Status != ekstypes.ClusterStatusActive {
		return nil, fmt.Errorf("eks: cluster %q is %s, not ACTIVE", ref.Name, c.Status)
	}
	return c, nil
}

// describeAny returns the cluster in whatever state it is, or a
// *cluster.NotFoundError.
func (p *provider) describeAny(ctx context.Context, ref cluster.Ref) (*ekstypes.Cluster, error) {
	if err := checkName(ref); err != nil {
		return nil, err
	}
	out, err := p.api.DescribeCluster(ctx, &awseks.DescribeClusterInput{Name: aws.String(ref.Name)})
	switch {
	case isNotFound(err):
		return nil, &cluster.NotFoundError{Provider: Name(), Ref: ref}
	case err != nil:
		return nil, fmt.Errorf("eks: describing cluster %q: %w", ref.Name, err)
	case out.Cluster == nil:
		return nil, fmt.Errorf("eks: describing cluster %q: no cluster in the answer", ref.Name)
	}
	return out.Cluster, nil
}

// isNotFound reports whether err is EKS's answer for something that is not
// there.
func isNotFound(err error) bool {
	var nf *ekstypes.ResourceNotFoundException
	return errors.As(err, &nf)
}

// kubeconfig is a kubeconfig for c with a new token, its CA verified.
func (p *provider) kubeconfig(ctx context.Context, c *ekstypes.Cluster) ([]byte, error) {
	name := aws.ToString(c.Name)
	if c.CertificateAuthority == nil || aws.ToString(c.CertificateAuthority.Data) == "" {
		return nil, fmt.Errorf("eks: cluster %q has no certificate authority", name)
	}
	ca, err := base64.StdEncoding.DecodeString(aws.ToString(c.CertificateAuthority.Data))
	if err != nil {
		return nil, fmt.Errorf("eks: cluster %q: its certificate authority: %w", name, err)
	}
	if aws.ToString(c.Endpoint) == "" {
		return nil, fmt.Errorf("eks: cluster %q has no endpoint", name)
	}
	token, err := p.token(ctx, name)
	if err != nil {
		return nil, fmt.Errorf("eks: a token for cluster %q: %w", name, err)
	}
	cfg := clientcmdapi.NewConfig()
	cfg.Clusters[name] = &clientcmdapi.Cluster{Server: aws.ToString(c.Endpoint), CertificateAuthorityData: ca}
	cfg.AuthInfos[name] = &clientcmdapi.AuthInfo{Token: token}
	cfg.Contexts[name] = &clientcmdapi.Context{Cluster: name, AuthInfo: name}
	cfg.CurrentContext = name
	return clientcmd.Write(*cfg)
}

// connect reads a cluster: its EKS description, a kubeconfig and what it
// offers.
func (p *provider) connect(ctx context.Context, ref cluster.Ref) (*cluster.Info, *ekstypes.Cluster, []byte, error) {
	c, err := p.describe(ctx, ref)
	if err != nil {
		return nil, nil, nil, err
	}
	kc, err := p.kubeconfig(ctx, c)
	if err != nil {
		return nil, nil, nil, err
	}
	kcs, cfg, err := kube.Client(kc, Name())
	if err != nil {
		return nil, nil, nil, err
	}
	id, err := kube.ID(ctx, kcs)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("eks: cluster %q: %w", ref.Name, err)
	}
	caps, err := kube.Discover(ctx, kcs)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("eks: cluster %q: %w", ref.Name, err)
	}
	// EKS gives a LoadBalancer Service an address: through the AWS Load
	// Balancer Controller when it runs, else the cloud provider.
	caps.LoadBalancer = cluster.LoadBalancerProvided
	managed, err := p.nodeGroups(ctx, ref.Name)
	if err != nil {
		return nil, nil, nil, err
	}
	pools, poolsMakeLinux, err := nodePools(ctx, cfg, ref.Name)
	if err != nil {
		return nil, nil, nil, err
	}
	// A NodePool named like a managed node group is left out: a node
	// group's name must be unique.
	caps.NodeGroups = managed
	for _, g := range pools {
		if !slices.ContainsFunc(managed, func(m cluster.NodeGroup) bool { return m.Name == g.Name }) {
			caps.NodeGroups = append(caps.NodeGroups, g)
		}
	}
	identity, err := p.offersIdentity(ctx, c, kcs, len(managed) > 0 || poolsMakeLinux)
	if err != nil {
		return nil, nil, nil, err
	}
	if identity {
		// EKS's own admission adds the identity, and admits a pod without
		// it when that is unavailable.
		caps.WorkloadIdentity = &cluster.WorkloadIdentity{
			Request: cluster.IdentityByAssociation, FailMode: cluster.FailOpen,
		}
	}
	info := &cluster.Info{Ref: ref, Provider: Name(), ID: id, Owner: c.Tags[OwnerTag], Capabilities: caps}
	return info, c, kc, nil
}

// nodeGroups are the cluster's managed node groups, as EKS labels and
// taints their nodes.
func (p *provider) nodeGroups(ctx context.Context, name string) ([]cluster.NodeGroup, error) {
	names, err := p.nodeGroupNames(ctx, name)
	if err != nil {
		return nil, err
	}
	groups := make([]cluster.NodeGroup, 0, len(names))
	for _, n := range names {
		out, err := p.api.DescribeNodegroup(ctx, &awseks.DescribeNodegroupInput{
			ClusterName: aws.String(name), NodegroupName: aws.String(n),
		})
		if err != nil {
			return nil, fmt.Errorf("eks: describing node group %q of %q: %w", n, name, err)
		}
		g := cluster.NodeGroup{Name: n, Labels: map[string]string{"eks.amazonaws.com/nodegroup": n}}
		if ng := out.Nodegroup; ng != nil {
			for _, t := range ng.Taints {
				g.Taints = append(g.Taints, taint(t))
			}
		}
		groups = append(groups, g)
	}
	return groups, nil
}

// nodeGroupNames are the names of the cluster's managed node groups, sorted.
func (p *provider) nodeGroupNames(ctx context.Context, name string) ([]string, error) {
	var names []string
	in := &awseks.ListNodegroupsInput{ClusterName: aws.String(name)}
	for {
		out, err := p.api.ListNodegroups(ctx, in)
		if err != nil {
			return nil, fmt.Errorf("eks: listing node groups of %q: %w", name, err)
		}
		names = append(names, out.Nodegroups...)
		if aws.ToString(out.NextToken) == "" {
			break
		}
		in.NextToken = out.NextToken
	}
	slices.Sort(names)
	return names, nil
}

// taint is an EKS taint as "key[=value]:Effect".
func taint(t ekstypes.Taint) string {
	effect := map[ekstypes.TaintEffect]string{
		ekstypes.TaintEffectNoSchedule:       "NoSchedule",
		ekstypes.TaintEffectNoExecute:        "NoExecute",
		ekstypes.TaintEffectPreferNoSchedule: "PreferNoSchedule",
	}[t.Effect]
	kv := aws.ToString(t.Key)
	if v := aws.ToString(t.Value); v != "" {
		kv += "=" + v
	}
	return kv + ":" + effect
}

// computeTypeLabel is the label EKS puts on a node that is not a plain EC2
// instance: "fargate", "hybrid" or "auto".
const computeTypeLabel = "eks.amazonaws.com/compute-type"

// offersIdentity reports whether a pod can get a Pod Identity on the
// cluster: the agent runs (or Auto Mode provides it), and some pod can land
// on a Linux EC2 node. Auto Mode and Karpenter make nodes on demand, and a
// managed node group may be scaled to zero, so capacity (a managed node group,
// or a NodePool that may make Linux nodes) counts without a node in sight;
// else a node must be Linux and neither Fargate nor hybrid.
func (p *provider) offersIdentity(
	ctx context.Context,
	c *ekstypes.Cluster,
	kcs kubernetes.Interface,
	nodeGroups bool,
) (bool, error) {
	if c.ComputeConfig != nil && aws.ToBool(c.ComputeConfig.Enabled) {
		return true, nil
	}
	agent, err := p.hasPodIdentityAgent(ctx, aws.ToString(c.Name))
	if err != nil || !agent {
		return false, err
	}
	if nodeGroups {
		return true, nil
	}
	nodes, err := kcs.CoreV1().Nodes().List(ctx, metav1.ListOptions{})
	if err != nil {
		return false, fmt.Errorf("eks: listing the nodes of %q: %w", aws.ToString(c.Name), err)
	}
	for _, n := range nodes.Items {
		nodeOS := n.Labels[corev1.LabelOSStable]
		switch n.Labels[computeTypeLabel] {
		case "fargate", "hybrid":
			continue
		}
		if nodeOS == "" || nodeOS == "linux" {
			return true, nil
		}
	}
	return false, nil
}

// hasPodIdentityAgent reports whether the cluster runs EKS's Pod Identity
// agent add-on.
func (p *provider) hasPodIdentityAgent(ctx context.Context, name string) (bool, error) {
	out, err := p.api.DescribeAddon(ctx, &awseks.DescribeAddonInput{
		ClusterName: aws.String(name), AddonName: aws.String(podIdentityAgent),
	})
	switch {
	case isNotFound(err):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("eks: looking for %s on %q: %w", podIdentityAgent, name, err)
	}
	return out.Addon != nil && out.Addon.Status != ekstypes.AddonStatusCreateFailed &&
		out.Addon.Status != ekstypes.AddonStatusDeleting, nil
}

// Lookup returns the cluster, or a *cluster.NotFoundError.
func (p *provider) Lookup(ctx context.Context, ref cluster.Ref) (*cluster.Info, error) {
	info, _, _, err := p.connect(ctx, ref)
	return info, err
}

// Open connects to the cluster. The session's kubeconfig is minted anew,
// with a new token, each time it is asked for.
func (p *provider) Open(ctx context.Context, ref cluster.Ref) (cluster.Session, error) {
	info, c, kc, err := p.connect(ctx, ref)
	if err != nil {
		return nil, err
	}
	cl := engine.Cluster{Provider: Name(), Name: ref.Name, ID: info.ID}
	return session.New(cl, kc, info.Capabilities, session.WithKubeconfigFunc(func(ctx context.Context) ([]byte, error) {
		return p.kubeconfig(ctx, c)
	})), nil
}

// Describe adds the server, version and nodes to Lookup's answer, with the
// cluster's ARN and platform version.
func (p *provider) Describe(ctx context.Context, ref cluster.Ref) (*cluster.Description, error) {
	info, c, kc, err := p.connect(ctx, ref)
	if err != nil {
		return nil, err
	}
	kcs, cfg, err := kube.Client(kc, Name())
	if err != nil {
		return nil, err
	}
	d := &cluster.Description{Info: *info}
	if err := kube.Describe(ctx, kcs, cfg, d); err != nil {
		return nil, fmt.Errorf("eks: cluster %q: %w", ref.Name, err)
	}
	d.Details = []cluster.Detail{
		{Name: "arn", Value: aws.ToString(c.Arn)},
		{Name: "region", Value: p.opts.Region},
		{Name: "platform version", Value: aws.ToString(c.PlatformVersion)},
	}
	return d, nil
}
