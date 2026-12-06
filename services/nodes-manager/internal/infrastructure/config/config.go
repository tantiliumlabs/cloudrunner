package config

import (
	"fmt"
	"os"
	"strconv"

	"github.com/joho/godotenv"
	"gopkg.in/yaml.v3"

	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/domain/entity"
)

// Config represents the application configuration
type Config struct {
	App        AppConfig        `yaml:"app"`
	Kubernetes KubernetesConfig `yaml:"kubernetes"`
	CloudAWS   CloudAWSConfig   `yaml:"cloud_aws"`
	CloudGCP   CloudGCPConfig   `yaml:"cloud_gcp"`
	Cluster    ClusterConfig    `yaml:"cluster"`
	Metrics    MetricsConfig    `yaml:"metrics"`
	Database   DatabaseConfig   `yaml:"database"`
	Logging    LoggingConfig    `yaml:"logging"`
}

// AppConfig represents application configuration
type AppConfig struct {
	Name            string `yaml:"name"`
	Version         string `yaml:"version"`
	Environment     string `yaml:"environment"`
	Port            int    `yaml:"port"`
	GracefulTimeout int    `yaml:"graceful_timeout_seconds"`
}

// KubernetesConfig represents Kubernetes configuration
type KubernetesConfig struct {
	KubeconfigPath string `yaml:"kubeconfig_path"`
	InCluster      bool   `yaml:"in_cluster"`
	ContextName    string `yaml:"context_name"`
}

// CloudAWSConfig represents AWS cloud configuration
type CloudAWSConfig struct {
	Enabled         bool   `yaml:"enabled"`
	Region          string `yaml:"region"`
	AccessKeyID     string `yaml:"access_key_id"`
	SecretAccessKey string `yaml:"secret_access_key"`
	AssumeRoleARN   string `yaml:"assume_role_arn"`
	SubnetID        string `yaml:"subnet_id"`
	SecurityGroupID string `yaml:"security_group_id"`
	KeyPairName     string `yaml:"key_pair_name"`
	ImageID         string `yaml:"image_id"`
	VpcID           string `yaml:"vpc_id"`
}

// CloudGCPConfig represents GCP cloud configuration
type CloudGCPConfig struct {
	Enabled         bool   `yaml:"enabled"`
	ProjectID       string `yaml:"project_id"`
	Region          string `yaml:"region"`
	CredentialsPath string `yaml:"credentials_path"`
	ServiceAccount  string `yaml:"service_account"`
	Network         string `yaml:"network"`
	Subnetwork      string `yaml:"subnetwork"`
}

// ClusterConfig represents cluster configuration
type ClusterConfig struct {
	Name                  string              `yaml:"name"`
	MaxNodes              int                 `yaml:"max_nodes"`
	MinNodes              int                 `yaml:"min_nodes"`
	HeadroomPercentage    float64             `yaml:"headroom_percentage"`
	ScaleUpThreshold      float64             `yaml:"scale_up_threshold"`
	ScaleDownThreshold    float64             `yaml:"scale_down_threshold"`
	BinPackingStrategy    string              `yaml:"bin_packing_strategy"`
	AutoScalingEnabled    bool                `yaml:"auto_scaling_enabled"`
	ScanIntervalSeconds   int                 `yaml:"scan_interval_seconds"`
	CooldownPeriodSeconds int                 `yaml:"cooldown_period_seconds"`
	AllowedInstanceTypes  map[string][]string `yaml:"allowed_instance_types"`
	DryRunMode            bool                `yaml:"dry_run_mode"`

	// AutoUncordon* configure the reconciler that reverses a cordon left
	// behind by aws-node-termination-handler reacting to an AWS EC2 Spot
	// rebalance recommendation that never actually materialized into a
	// real interruption -- see internal/usecase/reconcile_cordon.go.
	AutoUncordonEnabled            bool `yaml:"auto_uncordon_enabled"`
	AutoUncordonGracePeriodMinutes int  `yaml:"auto_uncordon_grace_period_minutes"`
}

// MetricsConfig represents metrics configuration
type MetricsConfig struct {
	Enabled               bool   `yaml:"enabled"`
	PrometheusURL         string `yaml:"prometheus_url"`
	MetricsPort           int    `yaml:"metrics_port"`
	ScrapeIntervalSeconds int    `yaml:"scrape_interval_seconds"`
}

// DatabaseConfig represents database configuration
type DatabaseConfig struct {
	Type           string `yaml:"type"` // postgres, mysql, mongodb
	Host           string `yaml:"host"`
	Port           int    `yaml:"port"`
	Username       string `yaml:"username"`
	Password       string `yaml:"password"`
	Database       string `yaml:"database"`
	MaxConnections int    `yaml:"max_connections"`
	SSLMode        string `yaml:"ssl_mode"`
}

// LoggingConfig represents logging configuration
type LoggingConfig struct {
	Level      string `yaml:"level"`       // debug, info, warn, error
	Format     string `yaml:"format"`      // json, text
	OutputPath string `yaml:"output_path"` // stdout, stderr, file path
}

// LoadConfig loads configuration from a YAML file
func LoadConfig(configPath string) (*Config, error) {
	// Load environment variables
	_ = godotenv.Load()

	data, err := os.ReadFile(configPath)
	if err != nil {
		return nil, fmt.Errorf("failed to read config file: %w", err)
	}

	var config Config
	if err := yaml.Unmarshal(data, &config); err != nil {
		return nil, fmt.Errorf("failed to parse config file: %w", err)
	}

	// Override with environment variables
	config.overrideWithEnv()

	return &config, nil
}

// overrideWithEnv overrides configuration with environment variables
func (c *Config) overrideWithEnv() {
	if env := os.Getenv("APP_ENVIRONMENT"); env != "" {
		c.App.Environment = env
	}
	if port := os.Getenv("APP_PORT"); port != "" {
		if p, err := strconv.Atoi(port); err == nil {
			c.App.Port = p
		}
	}
	if kubeconfig := os.Getenv("KUBECONFIG"); kubeconfig != "" {
		c.Kubernetes.KubeconfigPath = kubeconfig
	}
	if awsRegion := os.Getenv("AWS_REGION"); awsRegion != "" {
		c.CloudAWS.Region = awsRegion
	}
	if gcpProject := os.Getenv("GCP_PROJECT_ID"); gcpProject != "" {
		c.CloudGCP.ProjectID = gcpProject
	}
	if v := os.Getenv("AUTO_UNCORDON_ENABLED"); v != "" {
		if b, err := strconv.ParseBool(v); err == nil {
			c.Cluster.AutoUncordonEnabled = b
		}
	}
	if v := os.Getenv("AUTO_UNCORDON_GRACE_PERIOD_MINUTES"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			c.Cluster.AutoUncordonGracePeriodMinutes = n
		}
	}
}

// ToClusterEntity converts ClusterConfig to domain entity
func (cc ClusterConfig) ToClusterEntity() *entity.Cluster {
	allowedInstanceTypes := make(map[entity.CloudProvider][]string, len(cc.AllowedInstanceTypes))
	for provider, instanceTypes := range cc.AllowedInstanceTypes {
		allowedInstanceTypes[entity.CloudProvider(provider)] = instanceTypes
	}

	return &entity.Cluster{
		Name: cc.Name,
		Config: entity.ClusterConfig{
			MaxNodes:              cc.MaxNodes,
			MinNodes:              cc.MinNodes,
			HeadroomPercentage:    cc.HeadroomPercentage,
			ScaleUpThreshold:      cc.ScaleUpThreshold,
			ScaleDownThreshold:    cc.ScaleDownThreshold,
			BinPackingStrategy:    entity.BinPackingStrategy(cc.BinPackingStrategy),
			AutoScalingEnabled:    cc.AutoScalingEnabled,
			ScanIntervalSeconds:   cc.ScanIntervalSeconds,
			CooldownPeriodSeconds: cc.CooldownPeriodSeconds,
			AllowedInstanceTypes:  allowedInstanceTypes,
			DryRunMode:            cc.DryRunMode,
		},
	}
}
