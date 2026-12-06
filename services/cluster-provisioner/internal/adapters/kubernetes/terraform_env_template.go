// Env-directory generation -- the piece flagged as an open gap in
// terraform-runner's own main.go doc comment: nothing previously generated
// the environments/<name>/ directory a fresh ProvisionJob's Terraform run
// actually applies. This file renders one, wiring together the EXISTING,
// unmodified vpc/security/compute modules (loadbalancer/route53 and the
// other unrelated platform concerns environments/development/main.tf also
// carries -- backups, velero, content-service S3 buckets, Cost Explorer,
// SNS alerts -- are deliberately NOT included; a fresh customer-provisioned
// cluster's own environment stays minimal), following the exact module
// variable contracts confirmed by reading environments/development/main.tf
// and each module's own variables.tf/outputs.tf directly (not guessed).
//
// Mounted into the Job as a ConfigMap volume at
// infrastructure/terraform/environments/<TerraformEnvironment>/ inside the
// cloned gitops-iac checkout -- module source paths ("../../modules/vpc")
// only resolve correctly at that exact relative depth, matching every
// existing environment directory.
package kubernetes

import (
	"bytes"
	"fmt"
	"os"
	"strings"
	"text/template"

	"github.com/tantiliumlabs/cloudrunner/services/cluster-provisioner/internal/core/domain"
)

var terraformEnvTemplate = template.Must(template.New("main.tf").Parse(`terraform {
  required_version = ">= 1.5.0"

  required_providers {
    aws = {
      source  = "hashicorp/aws"
      version = "~> 5.0"
    }
    tls = {
      source  = "hashicorp/tls"
      version = "~> 4.0"
    }
  }
}

# Credentials come from the Job's own AWS_ACCESS_KEY_ID/AWS_SECRET_ACCESS_KEY
# (or AWS_ROLE_ARN, for an assume_role credential -- the AWS provider's own
# standard environment-variable convention picks either up automatically),
# resolved once from auth-service's cloud_credentials store immediately
# before this Job was created. Never passed as literal provider arguments.
provider "aws" {
  region = "{{.Region}}"

  default_tags {
    tags = {
      Project     = "kubeopera"
      Environment = "{{.Environment}}"
      ManagedBy   = "cluster-provisioner"
      ClusterID   = "{{.ClusterID}}"
    }
  }
}

locals {
  cluster_name = "{{.Environment}}-kubeopera"
}

data "aws_ami" "ubuntu" {
  most_recent = true
  owners      = ["099720109477"]

  filter {
    name   = "name"
    values = ["ubuntu/images/hvm-ssd/ubuntu-jammy-22.04-amd64-server-*"]
  }

  filter {
    name   = "virtualization-type"
    values = ["hvm"]
  }
}

module "vpc" {
  source = "../../modules/vpc"

  environment        = "{{.Environment}}"
  cluster_name       = local.cluster_name
  vpc_cidr           = "{{.VPCCIDR}}"
  availability_zones = ["{{.AZ1}}", "{{.AZ2}}"]
  enable_nat_gateway = true
  single_nat_gateway = true
}

module "security" {
  source = "../../modules/security"

  environment       = "{{.Environment}}"
  vpc_id            = module.vpc.vpc_id
  vpc_cidr          = module.vpc.vpc_cidr
  allowed_ssh_cidr  = ["{{.VPCCIDR}}"]
  allowed_http_cidr = ["0.0.0.0/0"]
}

{{if gt .ControlPlaneCount 1}}
# ── API NLB: the stable control-plane endpoint multi-master requires ──────
# A plain, minimal Network Load Balancer for the API server (port 6443) --
# deliberately NOT modules/loadbalancer (that module also requires a real
# ACM certificate ARN + an ALB security group for HTTP/HTTPS ingress, which
# has nothing to do with a generated environment's own "stay minimal, no
# ALB/ACM/route53" design -- see this file's own top comment). Mirrors
# modules/loadbalancer's own aws_lb.k8s_api/target_group/listener shape
# exactly, just without the unrelated ALB baggage. Security is unchanged
# from that precedent: the NLB itself sits in public subnets, but actual
# 6443 traffic is still gated by the control-plane security group's own
# ingress rule (VPC CIDR only, confirmed in modules/security/main.tf) --
# NLBs preserve source IP by default, so traffic from outside the VPC is
# rejected at the target, not just left "reachable but pointless."
resource "aws_lb" "k8s_api" {
  name               = "{{.Environment}}-api-nlb"
  internal           = false
  load_balancer_type = "network"
  subnets            = module.vpc.public_subnet_ids

  enable_deletion_protection       = false
  enable_cross_zone_load_balancing = true
}

resource "aws_lb_target_group" "k8s_api" {
  name     = "{{.Environment}}-api-tg"
  port     = 6443
  protocol = "TCP"
  vpc_id   = module.vpc.vpc_id

  health_check {
    enabled             = true
    protocol            = "TCP"
    port                = 6443
    interval            = 30
    timeout             = 10
    healthy_threshold   = 3
    unhealthy_threshold = 3
  }

  deregistration_delay = 30
}

resource "aws_lb_target_group_attachment" "k8s_api" {
  count            = {{.ControlPlaneCount}}
  target_group_arn = aws_lb_target_group.k8s_api.arn
  target_id        = module.compute.control_plane_instance_ids[count.index]
  port             = 6443
}

resource "aws_lb_listener" "k8s_api" {
  load_balancer_arn = aws_lb.k8s_api.arn
  port              = "6443"
  protocol          = "TCP"

  default_action {
    type             = "forward"
    target_group_arn = aws_lb_target_group.k8s_api.arn
  }
}
{{end}}

module "compute" {
  source = "../../modules/compute"

  environment        = "{{.Environment}}"
  cluster_name       = local.cluster_name
  vpc_id             = module.vpc.vpc_id
  public_subnet_ids  = module.vpc.public_subnet_ids
  private_subnet_ids = module.vpc.private_subnet_ids
  data_subnet_ids    = module.vpc.data_subnet_ids

  bastion_security_group_id       = module.security.bastion_sg_id
  control_plane_security_group_id = module.security.control_plane_sg_id
  worker_security_group_id        = module.security.worker_sg_id
  etcd_security_group_id          = module.security.etcd_sg_id

  control_plane_count = {{.ControlPlaneCount}}
  worker_count        = {{.NodeCount}}
  etcd_count          = 0

  control_plane_instance_type = "{{.InstanceType}}"
  worker_instance_type        = "{{.InstanceType}}"

  ami_id                    = data.aws_ami.ubuntu.id
  iam_instance_profile_name = module.security.k8s_instance_profile_name
  key_name                  = module.security.ssh_key_name

  use_spot_workers = false

  ssm_parameter_prefix = "/kubeopera/{{.Environment}}/k8s"

  # Tier 2.4: self-sufficient control plane, zero SSH -- see
  # modules/compute/variables.tf's own doc comment. Every existing
  # environment leaves this unset; only cluster-provisioner-generated ones
  # opt in.
  enable_self_bootstrap_control_plane = true
  kubernetes_version                  = "{{.KubernetesVersion}}"
  {{if gt .ControlPlaneCount 1}}
  # Required whenever control_plane_count > 1 (enforced by the module's own
  # variable validation) -- the API NLB's DNS name above, a stable address
  # that survives the loss of any single control-plane node.
  control_plane_endpoint_override = aws_lb.k8s_api.dns_name
  {{end}}
}

# ── SSM parameters the control plane's own self-bootstrap user_data
# publishes into (join_token/ca_cert_hash/admin_kubeconfig) -- matches the
# exact existing convention already used by environments/development's own
# spot-workers.tf (api_endpoint is Terraform-managed and static; the other
# three start as PENDING placeholders the control plane overwrites once it
# actually boots and runs kubeadm init, which happens well after this
# apply itself returns). api_endpoint is the API NLB's DNS name for a
# multi-master cluster (control-plane joiners AND workers both poll this
# same parameter to find the API server -- losing node 0 must not strand
# either), or control-plane node 0's own private IP for the existing
# single-control-plane case, unchanged.
resource "aws_ssm_parameter" "k8s_api_endpoint" {
  name  = "/kubeopera/{{.Environment}}/k8s/api_endpoint"
  type  = "String"
  value = {{if gt .ControlPlaneCount 1}}aws_lb.k8s_api.dns_name{{else}}module.compute.control_plane_private_ips[0]{{end}}
}

resource "aws_ssm_parameter" "k8s_join_token" {
  name  = "/kubeopera/{{.Environment}}/k8s/join_token"
  type  = "SecureString"
  value = "PENDING"
  lifecycle {
    ignore_changes = [value]
  }
}

resource "aws_ssm_parameter" "k8s_ca_cert_hash" {
  name  = "/kubeopera/{{.Environment}}/k8s/ca_cert_hash"
  type  = "String"
  value = "PENDING"
  lifecycle {
    ignore_changes = [value]
  }
}

resource "aws_ssm_parameter" "k8s_certificate_key" {
  name  = "/kubeopera/{{.Environment}}/k8s/certificate_key"
  type  = "SecureString"
  value = "PENDING"
  lifecycle {
    ignore_changes = [value]
  }
}

resource "aws_ssm_parameter" "k8s_admin_kubeconfig" {
  name  = "/kubeopera/{{.Environment}}/k8s/admin_kubeconfig"
  type  = "SecureString"
  value = "PENDING"
  lifecycle {
    ignore_changes = [value]
  }
}

# control_plane_joined/<index> SSM parameters (the join-ordering relay --
# see modules/compute's control_plane_join_user_data doc comment) are
# deliberately NOT pre-created here: each bootstrap script publishes its
# own via 'aws ssm put-parameter --overwrite', which creates-if-absent
# just as well as it overwrites, and a joiner's own poll loop already
# tolerates "parameter doesn't exist yet" identically to "still PENDING"
# (both read back as empty/non-"true" and just keep polling) -- one less
# thing to keep in sync with .ControlPlaneCount here.

# Informational only -- terraform-runner polls the admin_kubeconfig SSM
# parameter directly (see cmd/runner/main.go) rather than reading this as a
# Terraform output, since the control plane publishes it asynchronously,
# well after this apply returns; a "kubeconfig" output sourced from
# aws_ssm_parameter's own value would just read back today's still-PENDING
# placeholder on first apply.
output "control_plane_private_ip" {
  value = module.compute.control_plane_private_ips[0]
}

output "vpc_id" {
  value = module.vpc.vpc_id
}
`))

// terraformEnvEKSTemplate wires vpc + the new eks module. Deliberately
// exposes only plain, non-sensitive outputs (cluster_name/cluster_endpoint/
// cluster_ca_certificate are all public information about the cluster, not
// credentials) -- terraform-runner constructs the actual kubeconfig
// (including the AWS credential its exec plugin needs) in Go, from these
// plus its own already-in-process AWS_ACCESS_KEY_ID/AWS_SECRET_ACCESS_KEY,
// rather than round-tripping the credential through a Terraform variable/
// output into state. Unlike the vanilla topology, nothing here is
// asynchronous: aws_eks_cluster blocks until the control plane is ACTIVE
// and aws_eks_node_group blocks until its nodes join, both within this
// same `terraform apply` -- so terraform-runner reads these outputs
// immediately after Apply returns, no SSM polling involved.
var terraformEnvEKSTemplate = template.Must(template.New("main-eks.tf").Parse(`terraform {
  required_version = ">= 1.5.0"

  required_providers {
    aws = {
      source  = "hashicorp/aws"
      version = "~> 5.0"
    }
  }
}

# Credentials come from the Job's own AWS_ACCESS_KEY_ID/AWS_SECRET_ACCESS_KEY
# (or AWS_ROLE_ARN, for an assume_role credential), resolved once from
# auth-service's cloud_credentials store immediately before this Job was
# created. Never passed as literal provider arguments or Terraform
# variables -- see this file's own top comment for why the credential also
# never flows through any output here.
provider "aws" {
  region = "{{.Region}}"

  default_tags {
    tags = {
      Project     = "kubeopera"
      Environment = "{{.Environment}}"
      ManagedBy   = "cluster-provisioner"
      ClusterID   = "{{.ClusterID}}"
    }
  }
}

locals {
  cluster_name = "{{.Environment}}-kubeopera"
}

module "vpc" {
  source = "../../modules/vpc"

  environment        = "{{.Environment}}"
  cluster_name       = local.cluster_name
  vpc_cidr           = "{{.VPCCIDR}}"
  availability_zones = ["{{.AZ1}}", "{{.AZ2}}"]
  enable_nat_gateway = true
  single_nat_gateway = true
}

module "eks" {
  source = "../../modules/eks"

  environment        = "{{.Environment}}"
  cluster_name       = local.cluster_name
  kubernetes_version = "{{.KubernetesVersionMajorMinor}}"

  vpc_id     = module.vpc.vpc_id
  subnet_ids = module.vpc.private_subnet_ids

  node_instance_types = ["{{.InstanceType}}"]
  node_desired_size   = {{.NodeCount}}
  node_min_size       = 1
  node_max_size       = {{.NodeMaxSize}}
}

output "cluster_name" {
  value = module.eks.cluster_name
}

output "cluster_endpoint" {
  value = module.eks.cluster_endpoint
}

output "cluster_ca_certificate" {
  value = module.eks.cluster_ca_certificate
}

output "vpc_id" {
  value = module.vpc.vpc_id
}
`))

// EnvTemplateData is the set of values a generated environment needs,
// derived from a ProvisionJob plus a couple of small, documented defaults
// (VPC CIDR, AZ suffixes) that have no equivalent field on ProvisionJob
// today.
type EnvTemplateData struct {
	Environment       string
	ClusterID         string
	Region            string
	VPCCIDR           string
	AZ1               string
	AZ2               string
	NodeCount         int
	NodeMaxSize       int
	InstanceType      string
	KubernetesVersion string
	// ControlPlaneCount is vanilla_kubeadm-only (EKS manages its own control
	// plane) -- gates whether the generated environment includes the API
	// NLB + wires modules/compute's control_plane_endpoint_override. 1
	// (the existing behavior, no NLB) unless the wizard asked for more.
	ControlPlaneCount int
	// KubernetesVersionMajorMinor is EKS-only -- aws_eks_cluster's own
	// `version` argument rejects a patch component (EKS itself only ever
	// versions by major.minor), unlike modules/compute's kubeadm-driven
	// kubernetes_version, which uses the full x.y.z form.
	KubernetesVersionMajorMinor string
}

// RenderTerraformEnvironment builds the generated environment's main.tf
// content for job, dispatching on job.Topology -- vanilla_kubeadm wires
// vpc+security+compute (see terraformEnvTemplate); eks wires vpc+eks (see
// terraformEnvEKSTemplate). VPCCIDR defaults to 10.50.0.0/16 -- distinct
// from the real development environment's own 10.2.0.0/16, though any
// RFC1918 block is fine here since every generated cluster gets its own
// independent VPC with no peering to any other environment. AZ1/AZ2
// default to "<region>a"/"<region>b" (the common AWS naming convention) --
// a known simplification; a handful of regions don't follow it and would
// need a real AZ-listing data source instead, not attempted here.
func RenderTerraformEnvironment(job *domain.ProvisionJob) (string, error) {
	instanceType := job.InstanceType
	if instanceType == "" {
		instanceType = "t3.medium"
	}
	nodeCount := job.NodeCount
	if nodeCount <= 0 {
		nodeCount = 2
	}
	kubernetesVersion := job.KubernetesVersion
	if kubernetesVersion == "" {
		kubernetesVersion = "1.31.0"
	}
	controlPlaneCount := job.ControlPlaneCount
	if controlPlaneCount <= 0 {
		controlPlaneCount = 1
	}

	data := EnvTemplateData{
		Environment:                 job.TerraformEnvironment,
		ClusterID:                   job.ClusterID,
		Region:                      job.Region,
		VPCCIDR:                     "10.50.0.0/16",
		AZ1:                         job.Region + "a",
		AZ2:                         job.Region + "b",
		NodeCount:                   nodeCount,
		NodeMaxSize:                 nodeCount * 2,
		InstanceType:                instanceType,
		KubernetesVersion:           kubernetesVersion,
		KubernetesVersionMajorMinor: majorMinor(kubernetesVersion),
		ControlPlaneCount:           controlPlaneCount,
	}

	tmpl := terraformEnvTemplate
	if job.Topology == domain.TopologyEKS {
		tmpl = terraformEnvEKSTemplate
	}

	var buf bytes.Buffer
	if err := tmpl.Execute(&buf, data); err != nil {
		return "", fmt.Errorf("render terraform environment: %w", err)
	}
	return buf.String(), nil
}

// majorMinor strips a semver-ish string ("1.31.0") down to "1.31" -- EKS's
// own `version` argument only ever accepts major.minor.
func majorMinor(version string) string {
	parts := strings.SplitN(version, ".", 3)
	if len(parts) < 2 {
		return version
	}
	return parts[0] + "." + parts[1]
}

// renderBackendTF returns backend.tf's content, following the exact
// existing environments/{development,staging,production}/backend.tf
// convention: a distinct S3 bucket per environment (never a shared bucket
// with just a distinct key -- confirmed that's not how any existing
// environment does it), S3-native locking (use_lockfile, the convention
// development itself has already moved to, over the older
// dynamodb_table mechanism staging/production still use).
//
// The bucket is <STATE_BUCKET_PREFIX><environment>; S3 names are global, so
// each platform environment sets its own prefix (production
// tantilium-terraform-state-). terraform-runner gets the same prefix
// through the Job env and must create the same bucket.
func renderBackendTF(job *domain.ProvisionJob) string {
	return fmt.Sprintf(`terraform {
  backend "s3" {
    bucket       = "%s%s"
    key          = "infrastructure/terraform.tfstate"
    region       = "%s"
    encrypt      = true
    use_lockfile = true
  }
}
`, StateBucketPrefix(), job.TerraformEnvironment, job.Region)
}

// DefaultStateBucketPrefix is the dev platform's state bucket prefix.
const DefaultStateBucketPrefix = "kubeopera-terraform-state-"

// StateBucketPrefix is STATE_BUCKET_PREFIX, or the dev default.
func StateBucketPrefix() string {
	if p := strings.TrimSpace(os.Getenv("STATE_BUCKET_PREFIX")); p != "" {
		return p
	}
	return DefaultStateBucketPrefix
}
