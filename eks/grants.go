// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package eks

import (
	"context"
	"fmt"

	"github.com/aws/aws-sdk-go-v2/aws"
	awseks "github.com/aws/aws-sdk-go-v2/service/eks"
	ekstypes "github.com/aws/aws-sdk-go-v2/service/eks/types"

	"github.com/blairham/cluster-providers/cluster"
)

// OwnerTag is the tag on a cluster, a node group or a Pod Identity
// association that names the [cluster.Settings.Owner] that made it.
const OwnerTag = "io.github.blairham.cluster-providers.owner"

// association is one Pod Identity association, described.
type association struct {
	id, namespace, serviceAccount, role, owner string
}

// Grant associates the ServiceAccount with the role ARN. Granting what is
// already granted changes nothing; a ServiceAccount associated with
// another role is refused, as EKS allows it one.
func (p *provider) Grant(ctx context.Context, ref cluster.Ref, g cluster.Grant) error {
	if err := p.granting(ctx, ref, g); err != nil {
		return err
	}
	have, err := p.associations(ctx, ref.Name, g.Namespace, g.ServiceAccount)
	if err != nil {
		return err
	}
	// EKS allows a ServiceAccount one association, so there is at most one.
	if len(have) > 0 {
		if a := have[0]; a.role != g.Role {
			return fmt.Errorf("eks: %s/%s is already associated with %s (%s); revoke it first",
				g.Namespace, g.ServiceAccount, a.role, a.id)
		}
		return nil
	}
	_, err = p.api.CreatePodIdentityAssociation(ctx, &awseks.CreatePodIdentityAssociationInput{
		ClusterName:    aws.String(ref.Name),
		Namespace:      aws.String(g.Namespace),
		ServiceAccount: aws.String(g.ServiceAccount),
		RoleArn:        aws.String(g.Role),
		Tags:           map[string]string{OwnerTag: p.settings.Owner},
	})
	if err != nil {
		return fmt.Errorf("eks: associating %s/%s with %s: %w", g.Namespace, g.ServiceAccount, g.Role, err)
	}
	return nil
}

// Revoke removes the ServiceAccount's association with the role. One that
// is not there is not an error; one another owner made is refused.
func (p *provider) Revoke(ctx context.Context, ref cluster.Ref, g cluster.Grant) error {
	if err := p.granting(ctx, ref, g); err != nil {
		return err
	}
	have, err := p.associations(ctx, ref.Name, g.Namespace, g.ServiceAccount)
	if err != nil {
		return err
	}
	for _, a := range have {
		if a.role != g.Role {
			continue
		}
		if a.owner != p.settings.Owner {
			return &cluster.NotOwnedError{Provider: Name(), Ref: ref, Owner: a.owner}
		}
		if _, err := p.api.DeletePodIdentityAssociation(ctx, &awseks.DeletePodIdentityAssociationInput{
			ClusterName: aws.String(ref.Name), AssociationId: aws.String(a.id),
		}); err != nil {
			return fmt.Errorf("eks: removing association %s: %w", a.id, err)
		}
	}
	return nil
}

// Grants lists every Pod Identity association of the cluster, whoever made
// it.
func (p *provider) Grants(ctx context.Context, ref cluster.Ref) ([]cluster.Grant, error) {
	if err := p.granting(ctx, ref, cluster.Grant{}); err != nil {
		return nil, err
	}
	have, err := p.associations(ctx, ref.Name, "", "")
	if err != nil {
		return nil, err
	}
	out := make([]cluster.Grant, 0, len(have))
	for _, a := range have {
		out = append(out, cluster.Grant{Namespace: a.namespace, ServiceAccount: a.serviceAccount, Role: a.role})
	}
	return out, nil
}

// granting checks that the cluster exists and runs the Pod Identity agent,
// without which an association gives a pod nothing, and that g names what
// it must (a zero g is not checked).
func (p *provider) granting(ctx context.Context, ref cluster.Ref, g cluster.Grant) error {
	if g != (cluster.Grant{}) {
		var problems []string
		for field, v := range map[string]string{"namespace": g.Namespace, "service account": g.ServiceAccount, "role": g.Role} {
			if v == "" {
				problems = append(problems, "grant: no "+field)
			}
		}
		if problems != nil {
			return &cluster.OptionsError{Provider: Name(), Problems: problems}
		}
	}
	// The same test as the capability Lookup reports, so the two never
	// disagree.
	info, _, _, err := p.connect(ctx, ref)
	if err != nil {
		return err
	}
	if info.Capabilities.WorkloadIdentity == nil {
		return &cluster.UnsupportedError{
			Provider: Name(),
			Op: fmt.Sprintf(
				"granting a workload identity on cluster %q, where no pod can use one: Pod Identity needs %s "+
					"or Auto Mode, and a Linux EC2 node; pods on Fargate never get one",
				ref.Name,
				podIdentityAgent,
			),
		}
	}
	return nil
}

// associations lists the cluster's associations, for one ServiceAccount
// when namespace and serviceAccount are given, each described.
func (p *provider) associations(ctx context.Context, name, namespace, serviceAccount string) ([]association, error) {
	in := &awseks.ListPodIdentityAssociationsInput{ClusterName: aws.String(name)}
	if namespace != "" {
		in.Namespace, in.ServiceAccount = aws.String(namespace), aws.String(serviceAccount)
	}
	var summaries []ekstypes.PodIdentityAssociationSummary
	for {
		out, err := p.api.ListPodIdentityAssociations(ctx, in)
		if err != nil {
			return nil, fmt.Errorf("eks: listing Pod Identity associations of %q: %w", name, err)
		}
		summaries = append(summaries, out.Associations...)
		if aws.ToString(out.NextToken) == "" {
			break
		}
		in.NextToken = out.NextToken
	}
	out := make([]association, 0, len(summaries))
	for _, s := range summaries {
		d, err := p.api.DescribePodIdentityAssociation(ctx, &awseks.DescribePodIdentityAssociationInput{
			ClusterName: aws.String(name), AssociationId: s.AssociationId,
		})
		if err != nil {
			return nil, fmt.Errorf("eks: describing association %s: %w", aws.ToString(s.AssociationId), err)
		}
		a := association{
			id: aws.ToString(s.AssociationId), namespace: aws.ToString(s.Namespace),
			serviceAccount: aws.ToString(s.ServiceAccount),
		}
		if d.Association != nil {
			a.role, a.owner = aws.ToString(d.Association.RoleArn), d.Association.Tags[OwnerTag]
		}
		out = append(out, a)
	}
	return out, nil
}
