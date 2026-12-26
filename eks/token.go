// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package eks

import (
	"context"
	"encoding/base64"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/sts"
	smithyhttp "github.com/aws/smithy-go/transport/http"
)

// tokenPrefix starts every token the EKS API server accepts.
const tokenPrefix = "k8s-aws-v1."

// clusterHeader names the cluster a token is for; it is signed, so a token
// for one cluster is refused by another.
const clusterHeader = "x-k8s-aws-id"

// stsToken makes EKS tokens with cfg's credentials: a presigned STS
// GetCallerIdentity request for the cluster, which the API server sends on
// to STS to learn who is calling. Presigning is local; nothing is sent.
func stsToken(cfg aws.Config) tokenFunc {
	presign := sts.NewPresignClient(sts.NewFromConfig(cfg))
	return func(ctx context.Context, name string) (string, error) {
		req, err := presign.PresignGetCallerIdentity(ctx, &sts.GetCallerIdentityInput{},
			func(o *sts.PresignOptions) {
				o.ClientOptions = append(o.ClientOptions, func(so *sts.Options) {
					so.APIOptions = append(so.APIOptions,
						smithyhttp.SetHeaderValue(clusterHeader, name),
						smithyhttp.SetHeaderValue("X-Amz-Expires", "60"),
					)
				})
			})
		if err != nil {
			return "", err
		}
		return tokenPrefix + base64.RawURLEncoding.EncodeToString([]byte(req.URL)), nil
	}
}
