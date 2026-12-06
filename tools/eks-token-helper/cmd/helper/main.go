// Command eks-token-helper is a kubeconfig exec-credential plugin (the
// client.authentication.k8s.io/v1beta1 protocol) that mints a short-lived
// EKS bearer token via a SigV4-presigned STS GetCallerIdentity request --
// the same mechanism `aws eks get-token`/aws-iam-authenticator use, via
// the same widely-used, battle-tested library those tools are themselves
// built on (sigs.k8s.io/aws-iam-authenticator/pkg/token), rather than a
// hand-rolled SigV4-presign implementation.
//
// Why this exists at all, instead of just shelling out to `aws eks
// get-token` directly from the generated kubeconfig: host-cluster-
// controller's own container image is gcr.io/distroless/static (no shell,
// no AWS CLI, deliberately minimal -- see its Dockerfile) and this
// controller (specifically targetRestConfig, which builds a client from
// whatever kubeconfig reconcileProvisioning stored) is the ONLY place a
// Tier-2-provisioned EKS cluster's kubeconfig is ever actually used.
// Shipping the full AWS CLI (Python + its dependency chain) into that
// image just for this one code path would be a real regression to its
// attack surface for every HostCluster this controller manages, including
// every already-live connect_existing one. This binary is a small,
// statically-compiled Go program instead -- deliberately its own separate
// Go module (not a package inside host-cluster-controller itself), so
// aws-iam-authenticator's own dependency tree (a real, sizeable bump to
// k8s.io/client-go et al., confirmed while building this) never touches
// that controller's own pinned versions -- it's compiled as a second
// binary in the same final container image instead (see
// host-cluster-controller/Dockerfile's multi-stage build).
//
// The AWS credentials this binary signs with are the SAME ones that
// provisioned the cluster (cluster-provisioner resolves them once from
// auth-service's cloud_credentials store and embeds them directly into
// the generated EKS kubeconfig's exec.env -- see terraform-runner's EKS
// kubeconfig construction) -- read here via the AWS SDK's own standard
// AWS_ACCESS_KEY_ID/AWS_SECRET_ACCESS_KEY environment-variable
// convention, which the exec plugin protocol passes through automatically
// from that same exec.env block. Nothing here depends on the calling
// pod's own ambient AWS credentials.
package main

import (
	"context"
	"fmt"
	"os"

	"sigs.k8s.io/aws-iam-authenticator/pkg/token"
)

func main() {
	clusterName := os.Getenv("EKS_CLUSTER_NAME")
	region := os.Getenv("AWS_REGION")
	if clusterName == "" || region == "" {
		fmt.Fprintln(os.Stderr, "eks-token-helper: EKS_CLUSTER_NAME and AWS_REGION are both required")
		os.Exit(1)
	}

	generator, err := token.NewGenerator(false, false)
	if err != nil {
		fmt.Fprintf(os.Stderr, "eks-token-helper: create token generator: %v\n", err)
		os.Exit(1)
	}

	tok, err := generator.GetWithOptions(context.Background(), &token.GetTokenOptions{
		ClusterID: clusterName,
		Region:    region,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "eks-token-helper: get token: %v\n", err)
		os.Exit(1)
	}

	// FormatJSON is aws-iam-authenticator's own ExecCredential-shape
	// formatter -- reusing it (rather than reimplementing the JSON
	// structure by hand) is what keeps this binary correct against
	// whatever exact clientauthentication API version client-go's exec
	// plugin loader expects (it also honors the KUBERNETES_EXEC_INFO env
	// var client-go sets to negotiate that version, which a hand-rolled
	// struct would have had to duplicate).
	fmt.Println(generator.FormatJSON(tok))
}
