// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package eks

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awseks "github.com/aws/aws-sdk-go-v2/service/eks"
	ekstypes "github.com/aws/aws-sdk-go-v2/service/eks/types"

	"github.com/blairham/cluster-providers/cluster"
)

// Planner is what the eks provider offers beside [cluster.Provider]: a
// read-only plan of what Ensure would create. Reach it by type assertion on
// the provider [New] or the driver returns.
type Planner interface {
	// Plan reports what Ensure would create for ref, creating nothing.
	Plan(ctx context.Context, ref cluster.Ref) (*Plan, error)
}

// Plan is what Ensure would create.
type Plan struct {
	// Cluster and Region name the cluster.
	Cluster string
	Region  string
	// Version is the Kubernetes version: the cluster's own when it exists,
	// else the one it would be created with (empty for EKS's default).
	Version string
	// Owner is the owner tag the cluster carries when it exists; empty
	// when it carries none.
	Owner string
	// NodeGroups are the managed node groups Ensure would create.
	NodeGroups []NodeGroupOptions
	// Exists is whether the cluster exists now.
	Exists bool
	// Create is whether Ensure would create the cluster.
	Create bool
	// PodIdentity is whether Ensure would install the Pod Identity agent.
	PodIdentity bool
}

// Plan reports what Ensure would create: for a missing cluster, the cluster
// and everything in the options when Create is set, and nothing without
// it; for a cluster this caller owns, the node groups and the agent it does
// not have yet; for any other cluster, nothing. It creates nothing.
func (p *provider) Plan(ctx context.Context, ref cluster.Ref) (*Plan, error) {
	plan := &Plan{Cluster: ref.Name, Region: p.opts.Region}
	c, err := p.describeAny(ctx, ref)
	switch {
	case errors.Is(err, cluster.ErrNotFound):
		if p.opts.Create {
			plan.Create, plan.Version, plan.PodIdentity = true, p.opts.Version, p.opts.PodIdentity
			plan.NodeGroups = slices.Clone(p.opts.NodeGroups)
		}
		return plan, nil
	case err != nil:
		return nil, err
	}
	plan.Exists, plan.Version, plan.Owner = true, aws.ToString(c.Version), c.Tags[OwnerTag]
	if !p.opts.Create || plan.Owner != p.settings.Owner {
		return plan, nil
	}
	have, err := p.nodeGroupNames(ctx, ref.Name)
	if err != nil {
		return nil, err
	}
	for _, g := range p.opts.NodeGroups {
		if !slices.Contains(have, g.Name) {
			plan.NodeGroups = append(plan.NodeGroups, g)
		}
	}
	if p.opts.PodIdentity {
		agent, err := p.hasPodIdentityAgent(ctx, ref.Name)
		if err != nil {
			return nil, err
		}
		plan.PodIdentity = !agent
	}
	return plan, nil
}

// Ensure returns the cluster when it exists. Without Options.Create it only
// attaches: a missing cluster is a *cluster.UnsupportedError. With it, a
// missing cluster is created, tagged with the caller's owner, with its node
// groups and (with PodIdentity) the Pod Identity agent; a cluster this
// caller owns gets what it is missing of those, so an Ensure that was
// interrupted is finished by the next; and any other cluster is a
// *cluster.NotOwnedError unless req.Adopt, which tags it as the caller's and
// adds nothing to it.
func (p *provider) Ensure(ctx context.Context, req cluster.Request) (*cluster.Info, error) {
	if !p.opts.Create {
		info, err := p.Lookup(ctx, req.Ref)
		if errors.Is(err, cluster.ErrNotFound) {
			return nil, &cluster.UnsupportedError{
				Provider: Name(),
				Op:       fmt.Sprintf("creating cluster %q when create was not asked for", req.Ref.Name),
			}
		}
		return info, err
	}
	c, err := p.describeAny(ctx, req.Ref)
	switch {
	case errors.Is(err, cluster.ErrNotFound):
		return p.create(ctx, req.Ref)
	case err != nil:
		return nil, err
	}
	if owner := c.Tags[OwnerTag]; owner != p.settings.Owner {
		if !req.Adopt {
			return nil, &cluster.NotOwnedError{Provider: Name(), Ref: req.Ref, Owner: owner}
		}
		if _, err := p.api.TagResource(ctx, &awseks.TagResourceInput{
			ResourceArn: c.Arn, Tags: p.ownerTags(),
		}); err != nil {
			return nil, fmt.Errorf("eks: tagging cluster %q as %q's: %w", req.Ref.Name, p.settings.Owner, err)
		}
		return p.Lookup(ctx, req.Ref)
	}
	if err := p.finish(ctx, req.Ref); err != nil {
		return nil, err
	}
	return p.Lookup(ctx, req.Ref)
}

// ownerTags are the tags on everything the provider creates.
func (p *provider) ownerTags() map[string]string {
	return map[string]string{OwnerTag: p.settings.Owner}
}

// create creates the cluster, tagged with the owner from the start, so a
// cluster whose creation is interrupted is still the caller's to finish or
// delete.
func (p *provider) create(ctx context.Context, ref cluster.Ref) (*cluster.Info, error) {
	o := p.opts
	in := &awseks.CreateClusterInput{
		Name:    aws.String(ref.Name),
		RoleArn: aws.String(o.RoleARN),
		ResourcesVpcConfig: &ekstypes.VpcConfigRequest{
			SubnetIds: o.Subnets, SecurityGroupIds: o.SecurityGroups,
		},
		// The caller reaches the cluster it made with the credentials
		// that made it, through an access entry EKS creates for them.
		AccessConfig: &ekstypes.CreateAccessConfigRequest{
			AuthenticationMode:                      ekstypes.AuthenticationModeApi,
			BootstrapClusterCreatorAdminPermissions: aws.Bool(true),
		},
		Tags: p.ownerTags(),
	}
	if o.Version != "" {
		in.Version = aws.String(o.Version)
	}
	if _, err := p.api.CreateCluster(ctx, in); err != nil {
		return nil, fmt.Errorf("eks: creating cluster %q: %w", ref.Name, err)
	}
	if err := p.finish(ctx, ref); err != nil {
		return nil, err
	}
	info, err := p.Lookup(ctx, ref)
	if err != nil {
		return nil, err
	}
	info.Created = true
	return info, nil
}

// finish waits for an owned cluster to be ACTIVE, then creates the node
// groups it is missing and waits for them, then installs the Pod Identity
// agent when asked and missing. The agent is not waited for: its pods need
// nodes, and a cluster may have none yet.
func (p *provider) finish(ctx context.Context, ref cluster.Ref) error {
	if err := p.waitCluster(ctx, ref); err != nil {
		return err
	}
	have, err := p.nodeGroupNames(ctx, ref.Name)
	if err != nil {
		return err
	}
	for _, g := range p.opts.NodeGroups {
		if slices.Contains(have, g.Name) {
			continue
		}
		if cerr := p.createNodeGroup(ctx, ref.Name, g); cerr != nil {
			return cerr
		}
	}
	for _, g := range p.opts.NodeGroups {
		if werr := p.waitNodeGroup(ctx, ref.Name, g.Name); werr != nil {
			return werr
		}
	}
	if !p.opts.PodIdentity {
		return nil
	}
	agent, err := p.hasPodIdentityAgent(ctx, ref.Name)
	if err != nil || agent {
		return err
	}
	if _, err := p.api.CreateAddon(ctx, &awseks.CreateAddonInput{
		ClusterName: aws.String(ref.Name), AddonName: aws.String(podIdentityAgent), Tags: p.ownerTags(),
	}); err != nil {
		return fmt.Errorf("eks: installing %s on %q: %w", podIdentityAgent, ref.Name, err)
	}
	return nil
}

func (p *provider) createNodeGroup(ctx context.Context, name string, g NodeGroupOptions) error {
	taints := make([]ekstypes.Taint, 0, len(g.Taints))
	for _, s := range g.Taints {
		t, err := parseTaint(s)
		if err != nil {
			return &cluster.OptionsError{Provider: Name(), Problems: []string{err.Error()}}
		}
		taints = append(taints, t)
	}
	_, err := p.api.CreateNodegroup(ctx, &awseks.CreateNodegroupInput{
		ClusterName:   aws.String(name),
		NodegroupName: aws.String(g.Name),
		NodeRole:      aws.String(g.NodeRoleARN),
		Subnets:       p.opts.Subnets,
		InstanceTypes: g.InstanceTypes,
		ScalingConfig: &ekstypes.NodegroupScalingConfig{
			MinSize: aws.Int32(g.Min), MaxSize: aws.Int32(g.Max), DesiredSize: aws.Int32(g.Desired),
		},
		Labels: g.Labels,
		Taints: taints,
		Tags:   p.ownerTags(),
	})
	if err != nil {
		return fmt.Errorf("eks: creating node group %q of %q: %w", g.Name, name, err)
	}
	return nil
}

// Delete removes the cluster, its node groups first, when it carries the
// caller's owner tag, and waits until it is gone; any other cluster is a
// *cluster.NotOwnedError and is not touched. A missing cluster is not an
// error.
func (p *provider) Delete(ctx context.Context, ref cluster.Ref) error {
	c, err := p.describeAny(ctx, ref)
	if errors.Is(err, cluster.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if owner := c.Tags[OwnerTag]; owner != p.settings.Owner {
		return &cluster.NotOwnedError{Provider: Name(), Ref: ref, Owner: owner}
	}
	if c.Status != ekstypes.ClusterStatusDeleting {
		if err := p.deleteNodeGroups(ctx, ref.Name); err != nil {
			return err
		}
		_, err := p.api.DeleteCluster(ctx, &awseks.DeleteClusterInput{Name: aws.String(ref.Name)})
		if err != nil && !isNotFound(err) {
			return fmt.Errorf("eks: deleting cluster %q: %w", ref.Name, err)
		}
	}
	return p.wait(ctx, fmt.Sprintf("cluster %q to be deleted", ref.Name), func(ctx context.Context) (bool, error) {
		c, err := p.describeAny(ctx, ref)
		switch {
		case errors.Is(err, cluster.ErrNotFound):
			return true, nil
		case err != nil:
			return false, err
		case c.Status == ekstypes.ClusterStatusFailed:
			return false, fmt.Errorf("eks: deleting cluster %q: it is FAILED", ref.Name)
		}
		return false, nil
	})
}

// deleteNodeGroups deletes every node group of a cluster being deleted,
// since EKS deletes no cluster that has one, and waits until they are gone.
func (p *provider) deleteNodeGroups(ctx context.Context, name string) error {
	groups, err := p.nodeGroupNames(ctx, name)
	if err != nil {
		return err
	}
	for _, g := range groups {
		_, err := p.api.DeleteNodegroup(ctx, &awseks.DeleteNodegroupInput{
			ClusterName: aws.String(name), NodegroupName: aws.String(g),
		})
		var inUse *ekstypes.ResourceInUseException
		// A node group already being deleted answers "in use".
		if err != nil && !isNotFound(err) && !errors.As(err, &inUse) {
			return fmt.Errorf("eks: deleting node group %q of %q: %w", g, name, err)
		}
	}
	for _, g := range groups {
		err := p.wait(
			ctx,
			fmt.Sprintf("node group %q of %q to be deleted", g, name),
			func(ctx context.Context) (bool, error) {
				ng, err := p.describeNodeGroup(ctx, name, g)
				switch {
				case isNotFound(err):
					return true, nil
				case err != nil:
					return false, err
				case ng.Status == ekstypes.NodegroupStatusDeleteFailed:
					return false, fmt.Errorf("eks: deleting node group %q of %q: it is DELETE_FAILED", g, name)
				}
				return false, nil
			},
		)
		if err != nil {
			return err
		}
	}
	return nil
}

func (p *provider) describeNodeGroup(ctx context.Context, name, group string) (*ekstypes.Nodegroup, error) {
	out, err := p.api.DescribeNodegroup(ctx, &awseks.DescribeNodegroupInput{
		ClusterName: aws.String(name), NodegroupName: aws.String(group),
	})
	if err != nil {
		return nil, err
	}
	if out.Nodegroup == nil {
		return nil, fmt.Errorf("eks: describing node group %q of %q: no node group in the answer", group, name)
	}
	return out.Nodegroup, nil
}

// waitCluster waits until the cluster is ACTIVE.
func (p *provider) waitCluster(ctx context.Context, ref cluster.Ref) error {
	return p.wait(ctx, fmt.Sprintf("cluster %q to be ACTIVE", ref.Name), func(ctx context.Context) (bool, error) {
		c, err := p.describeAny(ctx, ref)
		if err != nil {
			return false, err
		}
		switch c.Status {
		case ekstypes.ClusterStatusActive:
			return true, nil
		case ekstypes.ClusterStatusFailed, ekstypes.ClusterStatusDeleting:
			return false, fmt.Errorf("eks: cluster %q is %s", ref.Name, c.Status)
		}
		return false, nil
	})
}

// waitNodeGroup waits until the node group is no longer being created or
// updated. DEGRADED counts as there: the group exists, and Lookup reports
// it.
func (p *provider) waitNodeGroup(ctx context.Context, name, group string) error {
	what := fmt.Sprintf("node group %q of %q to be ACTIVE", group, name)
	return p.wait(ctx, what, func(ctx context.Context) (bool, error) {
		ng, err := p.describeNodeGroup(ctx, name, group)
		if err != nil {
			return false, fmt.Errorf("eks: describing node group %q of %q: %w", group, name, err)
		}
		switch ng.Status {
		case ekstypes.NodegroupStatusActive, ekstypes.NodegroupStatusDegraded:
			return true, nil
		case ekstypes.NodegroupStatusCreating, ekstypes.NodegroupStatusUpdating:
			return false, nil
		}
		return false, fmt.Errorf("eks: node group %q of %q is %s", group, name, ng.Status)
	})
}

// wait asks done every poll interval until it reports true or fails, or ctx
// ends.
func (p *provider) wait(ctx context.Context, what string, done func(context.Context) (bool, error)) error {
	for {
		ok, err := done(ctx)
		if err != nil || ok {
			return err
		}
		t := time.NewTimer(p.poll)
		select {
		case <-ctx.Done():
			t.Stop()
			return fmt.Errorf("eks: waiting for %s: %w", what, ctx.Err())
		case <-t.C:
		}
	}
}

// validNodeGroupName is an EKS node group name.
var validNodeGroupName = regexp.MustCompile(`^[0-9A-Za-z][0-9A-Za-z_-]{0,62}$`)

// checkCreate lists what is wrong with the options for creating a cluster.
func checkCreate(o Options) []string {
	var problems []string
	if o.RoleARN == "" {
		problems = append(problems, "roleARN: create needs the cluster's IAM role")
	}
	if len(o.Subnets) < 2 {
		problems = append(problems, "subnets: create needs at least two, in different availability zones")
	}
	seen := map[string]bool{}
	for i, g := range o.NodeGroups {
		at := fmt.Sprintf("nodeGroups[%d]", i)
		switch {
		case !validNodeGroupName.MatchString(g.Name):
			problems = append(problems, fmt.Sprintf(
				"%s: name %q: want 1 to 63 letters, digits, '-' or '_', starting with a letter or digit", at, g.Name,
			))
		case seen[g.Name]:
			problems = append(problems, fmt.Sprintf("%s: name %q is used twice", at, g.Name))
		}
		seen[g.Name] = true
		if g.NodeRoleARN == "" {
			problems = append(problems, at+": no nodeRoleARN")
		}
		if g.Min < 0 || g.Min > g.Desired || g.Desired > g.Max || g.Max < 1 {
			problems = append(problems, fmt.Sprintf(
				"%s: want 0 <= min <= desired <= max and max at least 1, have min %d, desired %d, max %d",
				at, g.Min, g.Desired, g.Max,
			))
		}
		for _, s := range g.Taints {
			if _, err := parseTaint(s); err != nil {
				problems = append(problems, at+": "+err.Error())
			}
		}
	}
	return problems
}

// parseTaint reads a taint written as "key[=value]:Effect", as [taint]
// writes one.
func parseTaint(s string) (ekstypes.Taint, error) {
	kv, effect, ok := strings.Cut(s, ":")
	e, known := map[string]ekstypes.TaintEffect{
		"NoSchedule":       ekstypes.TaintEffectNoSchedule,
		"NoExecute":        ekstypes.TaintEffectNoExecute,
		"PreferNoSchedule": ekstypes.TaintEffectPreferNoSchedule,
	}[effect]
	key, value, _ := strings.Cut(kv, "=")
	if !ok || !known || key == "" {
		return ekstypes.Taint{}, fmt.Errorf(
			"taint %q: want key[=value]:Effect, Effect NoSchedule, NoExecute or PreferNoSchedule", s,
		)
	}
	t := ekstypes.Taint{Key: aws.String(key), Effect: e}
	if value != "" {
		t.Value = aws.String(value)
	}
	return t, nil
}
