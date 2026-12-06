// Command runner is the entrypoint of the terraform-runner container image
// (Phase 15, Tier 2.1/2.2) -- the single container cluster-provisioner's
// Job actually runs Terraform in, using HashiCorp's own terraform-exec Go
// library (the plan's explicit chosen mechanism, over raw exec.Command) so
// init/apply results come back as real errors rather than parsed stdout.
//
// Kubeconfig retrieval differs by topology, branched on the TOPOLOGY env
// var cluster-provisioner sets:
//
//   - vanilla_kubeadm: NOT a Terraform output. The generated environment's
//     control plane (modules/compute's enable_self_bootstrap_control_plane
//     user_data) publishes its admin.conf to SSM Parameter Store
//     asynchronously, well after `terraform apply` itself returns (kubeadm
//     init + Calico + AWS CCM install all happen on the instance's own
//     boot, not during apply) -- a Terraform output sourced from the same
//     aws_ssm_parameter resource would just read back that resource's
//     still-"PENDING" placeholder value on first apply. So this binary
//     polls SSM directly (via the AWS CLI already in this image) after
//     apply succeeds, instead.
//   - eks: nothing asynchronous -- aws_eks_cluster blocks until the control
//     plane is ACTIVE and aws_eks_node_group blocks until its nodes join,
//     both within Apply itself. This binary reads the plain (non-
//     sensitive) cluster_name/cluster_endpoint/cluster_ca_certificate
//     outputs immediately afterward and constructs the kubeconfig directly
//     in Go, embedding this same process's own AWS credential into the
//     kubeconfig's exec plugin -- see buildEKSKubeconfig's own comment for
//     why the credential is embedded here rather than round-tripped
//     through Terraform state.
package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/hashicorp/terraform-exec/tfexec"
	"gopkg.in/yaml.v3"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
)

const (
	kubeconfigPollInterval = 20 * time.Second
	kubeconfigPollTimeout  = 20 * time.Minute
)

func main() {
	if err := run(); err != nil {
		log.Fatalf("terraform-runner: %v", err)
	}
}

func run() error {
	ctx := context.Background()

	envDir := strings.TrimSpace(os.Getenv("TF_ENV_DIR"))
	if envDir == "" {
		return fmt.Errorf("TF_ENV_DIR is required")
	}
	outputNamespace := strings.TrimSpace(os.Getenv("OUTPUT_NAMESPACE"))
	outputSecretName := strings.TrimSpace(os.Getenv("OUTPUT_SECRET_NAME"))
	if outputNamespace == "" || outputSecretName == "" {
		return fmt.Errorf("OUTPUT_NAMESPACE and OUTPUT_SECRET_NAME are required")
	}
	clusterEnvironment := strings.TrimSpace(os.Getenv("CLUSTER_ENVIRONMENT"))
	if clusterEnvironment == "" {
		return fmt.Errorf("CLUSTER_ENVIRONMENT is required")
	}
	region := strings.TrimSpace(os.Getenv("TF_VAR_region"))
	if region == "" {
		return fmt.Errorf("TF_VAR_region is required")
	}

	if info, err := os.Stat(envDir); err != nil || !info.IsDir() {
		return fmt.Errorf("terraform environment directory %s does not exist -- cluster-provisioner should have mounted a generated one there before this container started", envDir)
	}

	if err := ensureBackendBucket(ctx, clusterEnvironment, region); err != nil {
		return fmt.Errorf("ensure terraform backend bucket: %w", err)
	}

	terraformPath, err := exec.LookPath("terraform")
	if err != nil {
		return fmt.Errorf("terraform binary not found on PATH: %w", err)
	}
	tf, err := tfexec.NewTerraform(envDir, terraformPath)
	if err != nil {
		return fmt.Errorf("init terraform-exec: %w", err)
	}
	tf.SetStdout(os.Stdout)
	tf.SetStderr(os.Stderr)

	log.Println("running terraform init")
	if err := tf.Init(ctx, tfexec.Upgrade(false)); err != nil {
		return fmt.Errorf("terraform init: %w", err)
	}

	// TF_VAR_* values are already set as process environment variables by
	// cluster-provisioner's Job spec -- terraform itself reads these
	// natively. Likewise AWS_ACCESS_KEY_ID/AWS_SECRET_ACCESS_KEY (access_key
	// credentials) are picked up by the AWS provider's own standard
	// environment-variable convention automatically. AWS_ROLE_ARN
	// (assume_role credentials) is exposed as an env var for the generated
	// environment's own provider block to reference if extended to support
	// it later -- the generated template today only wires access-key auth.
	log.Println("running terraform apply")
	if err := tf.Apply(ctx); err != nil {
		return fmt.Errorf("terraform apply: %w", err)
	}

	topology := strings.TrimSpace(os.Getenv("TOPOLOGY"))
	var kubeconfig string
	switch topology {
	case "eks":
		log.Println("terraform apply succeeded -- reading EKS cluster outputs")
		kubeconfig, err = buildEKSKubeconfig(ctx, tf, region)
		if err != nil {
			return fmt.Errorf("build eks kubeconfig: %w", err)
		}
	default:
		log.Println("terraform apply succeeded -- waiting for the control plane to publish its kubeconfig")
		kubeconfig, err = pollKubeconfigFromSSM(ctx, clusterEnvironment, region)
		if err != nil {
			return fmt.Errorf("wait for kubeconfig: %w", err)
		}
	}

	if err := publishOutputSecret(ctx, outputNamespace, outputSecretName, kubeconfig); err != nil {
		return fmt.Errorf("publish outputs secret: %w", err)
	}
	log.Println("terraform apply succeeded, kubeconfig retrieved and published")
	return nil
}

// ensureBackendBucket creates the per-environment S3 state bucket if it
// doesn't already exist, with versioning + default encryption + a public-
// access block -- a smaller subset of infrastructure/scripts/bootstrap/
// setup-terraform-backend.sh's own logic (that script additionally
// provisions a separate access-logging bucket and a lifecycle policy,
// skipped here as non-essential to state correctness/safety for a first
// pass). Idempotent -- safe to call on every apply, matching the existing
// script's own "called idempotently before every apply" convention.
func ensureBackendBucket(ctx context.Context, environment, region string) error {
	// STATE_BUCKET_PREFIX comes from cluster-provisioner and matches the
	// backend.tf it rendered (S3 names are global, so each platform
	// environment has its own prefix).
	prefix := strings.TrimSpace(os.Getenv("STATE_BUCKET_PREFIX"))
	if prefix == "" {
		prefix = "kubeopera-terraform-state-"
	}
	bucket := prefix + environment

	checkCmd := exec.CommandContext(ctx, "aws", "s3api", "head-bucket", "--bucket", bucket, "--region", region)
	if checkCmd.Run() == nil {
		log.Printf("backend bucket %s already exists", bucket)
		return nil
	}

	log.Printf("creating backend bucket %s in %s", bucket, region)
	createArgs := []string{"s3api", "create-bucket", "--bucket", bucket, "--region", region}
	if region != "us-east-1" {
		createArgs = append(createArgs, "--create-bucket-configuration", "LocationConstraint="+region)
	}
	if out, err := exec.CommandContext(ctx, "aws", createArgs...).CombinedOutput(); err != nil {
		return fmt.Errorf("create-bucket: %w (%s)", err, strings.TrimSpace(string(out)))
	}

	steps := [][]string{
		{"s3api", "put-bucket-versioning", "--bucket", bucket, "--versioning-configuration", "Status=Enabled"},
		{"s3api", "put-bucket-encryption", "--bucket", bucket, "--server-side-encryption-configuration",
			`{"Rules":[{"ApplyServerSideEncryptionByDefault":{"SSEAlgorithm":"AES256"}}]}`},
		{"s3api", "put-public-access-block", "--bucket", bucket, "--public-access-block-configuration",
			"BlockPublicAcls=true,IgnorePublicAcls=true,BlockPublicPolicy=true,RestrictPublicBuckets=true"},
	}
	for _, args := range steps {
		if out, err := exec.CommandContext(ctx, "aws", args...).CombinedOutput(); err != nil {
			return fmt.Errorf("%s: %w (%s)", args[1], err, strings.TrimSpace(string(out)))
		}
	}
	return nil
}

// pollKubeconfigFromSSM polls /kubeopera/<environment>/k8s/admin_kubeconfig
// until the control plane's own user_data has published a real value (not
// the "PENDING" placeholder the generated Terraform environment creates it
// with) -- see this file's own top-level doc comment for why this can't be
// a Terraform output. Returns the raw (already base64-decoded) kubeconfig
// YAML.
func pollKubeconfigFromSSM(ctx context.Context, environment, region string) (string, error) {
	paramName := fmt.Sprintf("/kubeopera/%s/k8s/admin_kubeconfig", environment)
	deadline := time.Now().Add(kubeconfigPollTimeout)

	for attempt := 1; time.Now().Before(deadline); attempt++ {
		cmd := exec.CommandContext(ctx, "aws", "ssm", "get-parameter",
			"--region", region, "--name", paramName, "--with-decryption",
			"--query", "Parameter.Value", "--output", "text")
		out, err := cmd.Output()
		value := strings.TrimSpace(string(out))
		if err == nil && value != "" && value != "PENDING" {
			decoded, decErr := base64.StdEncoding.DecodeString(value)
			if decErr != nil {
				return "", fmt.Errorf("decode admin_kubeconfig SSM value: %w", decErr)
			}
			log.Printf("kubeconfig published to SSM after %d attempt(s)", attempt)
			return string(decoded), nil
		}
		log.Printf("waiting for control plane to publish kubeconfig (attempt %d)...", attempt)
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(kubeconfigPollInterval):
		}
	}
	return "", fmt.Errorf("timed out after %s waiting for %s to be published", kubeconfigPollTimeout, paramName)
}

// buildEKSKubeconfig constructs a real, working kubeconfig for an EKS
// cluster directly from Terraform's own plain outputs -- no polling
// involved (see this file's own top-level doc comment for why EKS and
// vanilla_kubeadm need different strategies here).
//
// The AWS credential that provisioned this cluster (this process's own
// AWS_ACCESS_KEY_ID/AWS_SECRET_ACCESS_KEY, resolved once by cluster-
// provisioner from auth-service's cloud_credentials store before this Job
// was even created) is embedded directly into the kubeconfig's exec.env
// block, deliberately NOT routed through a Terraform variable/output into
// state -- state files are a well-known place credentials leak, and there
// is no need to put it there when this process already holds the value
// in-memory. The exec plugin itself (command: /eks-token-helper) is a
// small companion Go binary shipped in host-cluster-controller's own
// image (not this one -- this kubeconfig is only ever actually *used* by
// host-cluster-controller's targetRestConfig, never by terraform-runner
// itself) -- see eks-token-helper's own doc comment for why a full AWS
// CLI shell-out wasn't used instead (host-cluster-controller runs
// gcr.io/distroless/static, no shell, no AWS CLI, deliberately minimal).
//
// Known gap, not solved by this function: only credential_type=access_key
// is threaded all the way through to a working exec plugin today. An
// assume_role credential (AWS_ROLE_ARN) would need the exec plugin to
// perform an sts:AssumeRole itself using an additional env var here --
// not implemented; a provisioning request against an assume_role
// credential should be rejected earlier in the chain until this is built,
// not silently produce a kubeconfig that can't actually authenticate.
func buildEKSKubeconfig(ctx context.Context, tf *tfexec.Terraform, region string) (string, error) {
	outputs, err := tf.Output(ctx)
	if err != nil {
		return "", fmt.Errorf("read terraform outputs: %w", err)
	}
	clusterName, err := readStringOutput(outputs, "cluster_name")
	if err != nil {
		return "", err
	}
	endpoint, err := readStringOutput(outputs, "cluster_endpoint")
	if err != nil {
		return "", err
	}
	caCert, err := readStringOutput(outputs, "cluster_ca_certificate")
	if err != nil {
		return "", err
	}

	accessKeyID := os.Getenv("AWS_ACCESS_KEY_ID")
	secretAccessKey := os.Getenv("AWS_SECRET_ACCESS_KEY")
	if accessKeyID == "" || secretAccessKey == "" {
		return "", fmt.Errorf("AWS_ACCESS_KEY_ID/AWS_SECRET_ACCESS_KEY are required to build an EKS kubeconfig (assume_role credentials are not yet supported end-to-end -- see this function's own doc comment)")
	}

	cfg := eksKubeconfig{
		APIVersion: "v1",
		Kind:       "Config",
		Clusters: []kubeconfigNamedCluster{{
			Name: clusterName,
			Cluster: kubeconfigCluster{
				Server:                   endpoint,
				CertificateAuthorityData: caCert,
			},
		}},
		Contexts: []kubeconfigNamedContext{{
			Name: clusterName,
			Context: kubeconfigContext{
				Cluster: clusterName,
				User:    clusterName,
			},
		}},
		CurrentContext: clusterName,
		Users: []kubeconfigNamedUser{{
			Name: clusterName,
			User: kubeconfigUser{
				Exec: kubeconfigExec{
					APIVersion: "client.authentication.k8s.io/v1beta1",
					Command:    "/eks-token-helper",
					Env: []kubeconfigExecEnv{
						{Name: "EKS_CLUSTER_NAME", Value: clusterName},
						{Name: "AWS_REGION", Value: region},
						{Name: "AWS_ACCESS_KEY_ID", Value: accessKeyID},
						{Name: "AWS_SECRET_ACCESS_KEY", Value: secretAccessKey},
					},
					InteractiveMode: "Never",
				},
			},
		}},
	}

	out, err := yaml.Marshal(cfg)
	if err != nil {
		return "", fmt.Errorf("marshal eks kubeconfig: %w", err)
	}
	return string(out), nil
}

// readStringOutput decodes one Terraform string output -- tfexec.Output
// returns each value as a raw JSON message (a JSON-quoted string, for a
// plain string output), so this goes through encoding/json rather than
// naive trimming, to correctly handle any escape sequence a real value
// might contain.
func readStringOutput(outputs map[string]tfexec.OutputMeta, key string) (string, error) {
	meta, ok := outputs[key]
	if !ok {
		return "", fmt.Errorf("terraform output %q not found", key)
	}
	var value string
	if err := json.Unmarshal(meta.Value, &value); err != nil {
		return "", fmt.Errorf("decode terraform output %q: %w", key, err)
	}
	return value, nil
}

// eksKubeconfig and its nested types are a minimal subset of a real
// kubeconfig's shape -- just enough fields for a single-cluster,
// single-context, exec-authenticated config. Marshaled via a real YAML
// library (not string formatting) specifically so field values containing
// YAML-significant characters (the CA certificate's base64 output can
// rarely include a leading/trailing character a naive Sprintf wouldn't
// quote correctly) are always encoded correctly.
type eksKubeconfig struct {
	APIVersion     string                   `yaml:"apiVersion"`
	Kind           string                   `yaml:"kind"`
	Clusters       []kubeconfigNamedCluster `yaml:"clusters"`
	Contexts       []kubeconfigNamedContext `yaml:"contexts"`
	CurrentContext string                   `yaml:"current-context"`
	Users          []kubeconfigNamedUser    `yaml:"users"`
}

type kubeconfigNamedCluster struct {
	Name    string            `yaml:"name"`
	Cluster kubeconfigCluster `yaml:"cluster"`
}

type kubeconfigCluster struct {
	Server                   string `yaml:"server"`
	CertificateAuthorityData string `yaml:"certificate-authority-data"`
}

type kubeconfigNamedContext struct {
	Name    string            `yaml:"name"`
	Context kubeconfigContext `yaml:"context"`
}

type kubeconfigContext struct {
	Cluster string `yaml:"cluster"`
	User    string `yaml:"user"`
}

type kubeconfigNamedUser struct {
	Name string         `yaml:"name"`
	User kubeconfigUser `yaml:"user"`
}

type kubeconfigUser struct {
	Exec kubeconfigExec `yaml:"exec"`
}

type kubeconfigExec struct {
	APIVersion      string              `yaml:"apiVersion"`
	Command         string              `yaml:"command"`
	Env             []kubeconfigExecEnv `yaml:"env"`
	InteractiveMode string              `yaml:"interactiveMode"`
}

type kubeconfigExecEnv struct {
	Name  string `yaml:"name"`
	Value string `yaml:"value"`
}

// publishOutputSecret writes the resulting kubeconfig via this pod's own
// in-cluster ServiceAccount (the "terraform-runner" ServiceAccount,
// scoped by RBAC to create/update Secrets in OUTPUT_NAMESPACE only --
// see gitops/fluxcd/apps/cluster-provisioner/base/rbac.yaml) -- this is
// the actual write-back mechanism cluster-provisioner's own
// TerraformJobRunner.Outputs reads from afterward.
func publishOutputSecret(ctx context.Context, namespace, name, kubeconfig string) error {
	cfg, err := rest.InClusterConfig()
	if err != nil {
		return fmt.Errorf("load in-cluster config: %w", err)
	}
	clientset, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return fmt.Errorf("build clientset: %w", err)
	}

	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace},
		StringData: map[string]string{"kubeconfig": kubeconfig},
		Type:       corev1.SecretTypeOpaque,
	}
	_, err = clientset.CoreV1().Secrets(namespace).Create(ctx, secret, metav1.CreateOptions{})
	if err != nil {
		// A retried apply against an already-provisioned cluster is a real
		// case (e.g. transient job restart) -- update in place rather than
		// failing on AlreadyExists.
		_, updateErr := clientset.CoreV1().Secrets(namespace).Update(ctx, secret, metav1.UpdateOptions{})
		if updateErr != nil {
			return fmt.Errorf("create secret: %w (update also failed: %v)", err, updateErr)
		}
	}
	return nil
}
