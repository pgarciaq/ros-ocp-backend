package cmd

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/spf13/cobra"
	_ "go.uber.org/automaxprocs"

	"github.com/redhatinsights/ros-ocp-backend/internal/api"
	"github.com/redhatinsights/ros-ocp-backend/internal/config"
	"github.com/redhatinsights/ros-ocp-backend/internal/db"
	"github.com/redhatinsights/ros-ocp-backend/internal/engine"
	"github.com/redhatinsights/ros-ocp-backend/internal/engine/vm"
	"github.com/redhatinsights/ros-ocp-backend/internal/ingestion"
	"github.com/redhatinsights/ros-ocp-backend/internal/kafka"
	"github.com/redhatinsights/ros-ocp-backend/internal/logging"
	"github.com/redhatinsights/ros-ocp-backend/internal/plugin"
	_ "github.com/redhatinsights/ros-ocp-backend/internal/plugins"
	"github.com/redhatinsights/ros-ocp-backend/internal/services"
	"github.com/redhatinsights/ros-ocp-backend/internal/services/housekeeper"
	"github.com/redhatinsights/ros-ocp-backend/internal/tags"
	"github.com/redhatinsights/ros-ocp-backend/internal/utils"
)

// runServiceStartup runs plugin registry init, tag DB health check, and startup logging.
func runServiceStartup(ctx context.Context) {
	startCmdLog := logging.GetLogger()
	startCmdLog.Info("Logging initialized")
	plugin.Init()
	// #1235: all raw VM pins were range/syntax-checked before Viper in
	// config.initConfig. This effective-settings pass catches cross-field
	// ordering violations, including unrounded GPU fractions that would
	// collapse to the same int32 basis-point value in the API projection.
	if err := vm.ValidateVMEnvConfig(); err != nil {
		startCmdLog.Fatal(err)
	}
	services.WireLibrobneMalformedJSONReporter()
	_ = db.GetPool()
	// #792: refuse to start on admin term configuration that cannot be
	// honoured — an invalid or unknown ROS_TERMS_* value must not be
	// silently ignored (the term would lock without the value applying).
	if err := engine.ValidateTermEnvConfig(); err != nil {
		startCmdLog.Fatal(err)
	}
	// #1068: a quota/cluster-quota value pinned by the environment must be
	// applied or stop startup. The resolvers drop a non-positive value while
	// locked_fields still reports it pinned, so an invalid pin both lies to the
	// tenant and hides the operator's mistake.
	if err := engine.ValidateThresholdEnvConfig(); err != nil {
		startCmdLog.Fatal(err)
	}
	engine.InitTermConfigCache(config.GetConfig())
	if err := config.ValidateSecurityConfig(); err != nil {
		startCmdLog.Fatal(err)
	}
	for _, msg := range config.ValidateConfig() {
		startCmdLog.Warn(msg)
	}
	if err := tags.RunStartupHealthCheck(ctx); err != nil {
		startCmdLog.Fatal(err)
	}
	logEnabledPlugins()
	engine.LogSettingsLockedStartup(startCmdLog.Warnf)
}

// logEnabledPlugins emits the enabled-plugin allowlist after registry filtering.
// Tested indirectly via E2E; startup log verified on SNO cluster.
func logEnabledPlugins() {
	enabled := plugin.Enabled()
	names := make([]string, 0, len(enabled))
	for _, p := range enabled {
		names = append(names, p.Name())
	}
	logging.GetLogger().Infof("Plugin registry: enabled plugins: [%s]", strings.Join(names, ", "))
}

var startCmd = &cobra.Command{Use: "start", Short: "Use to start ros-ocp-backend services"}

func ensureStartupPartitions(ctx context.Context) {
	pool := db.GetPool()
	if pool == nil {
		return
	}
	ingestion.EnsureIngestPartitionsAtStartup(ctx, pool)
	engine.EnsureRecommendationPartitionsAtStartup(ctx, pool)
}

var processorCmd = &cobra.Command{
	Use:   "processor",
	Short: "starts ros-ocp processor",
	Run: func(cmd *cobra.Command, args []string) {
		fmt.Println("starting ros-ocp processor")
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		runServiceStartup(ctx)
		cfg := config.GetConfig()
		engine.InitGPUEngine(cfg)
		vm.InitVMRecDefaults(cfg)
		go func() {
			if err := utils.Start_prometheus_server(); err != nil {
				logging.GetLogger().Errorf("prometheus metrics server: %v", err)
			}
		}()
		if !plugin.EnabledFor(plugin.KruizePluginName) {
			pool := db.GetPool()
			if pool != nil {
				ensureStartupPartitions(ctx)
				go engine.StartRetentionTicker(ctx, pool, cfg.RetentionMonths)
			}
		} else {
			utils.SetupKruizePerformanceProfile()
		}
		services.InitSynthManifestDebouncer(ctx)
		// #1183: deferred recommendation runs outlive the process that owed
		// them. Their obligations are rows written before the Kafka ack, so the
		// consumer must pick them back up before it starts taking new work.
		if pool := db.GetPool(); pool != nil {
			services.RehydrateSynthManifestRecommendations(ctx, pool)
		}
		kafka.StartConsumer(ctx, cfg.UploadTopic, services.ProcessReport)
	},
}

var recommendationPollerCmd = &cobra.Command{
	Use:   "recommendation-poller",
	Short: "starts ros-ocp recommendation-poller",
	Run: func(cmd *cobra.Command, args []string) {
		fmt.Println("starting ros-ocp recommendation-poller")
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		runServiceStartup(ctx)
		cfg := config.GetConfig()
		engine.InitGPUEngine(cfg)
		vm.InitVMRecDefaults(cfg)
		go func() {
			if err := utils.Start_prometheus_server(); err != nil {
				logging.GetLogger().Errorf("prometheus metrics server: %v", err)
			}
		}()
		kafka.StartConsumer(ctx, cfg.RecommendationTopic, services.PollForRecommendations, false)
	},
}

var apiCmd = &cobra.Command{
	Use:   "api",
	Short: "starts ros-ocp api server",
	Run: func(cmd *cobra.Command, args []string) {
		fmt.Println("Starting ros-ocp API server")
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		runServiceStartup(ctx)
		cfg := config.GetConfig()
		engine.InitGPUEngine(cfg)
		vm.InitVMRecDefaults(cfg)
		if pool := db.GetPool(); pool != nil {
			ensureStartupPartitions(ctx)
		}
		api.StartAPIServer(ctx)
	},
}

var houseKeeperCmd = &cobra.Command{
	Use:   "housekeeper",
	Short: "starts ros-ocp housekeeper service",
	Run: func(cmd *cobra.Command, args []string) {
		fmt.Println("starting ros-ocp housekeeper service")
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		runServiceStartup(ctx)
		sourcesFlag, _ := cmd.Flags().GetBool("sources")
		partitionFlag, _ := cmd.Flags().GetBool("partitions")
		correlateFlag, _ := cmd.Flags().GetBool("correlate")
		if sourcesFlag {
			housekeeper.StartSourcesListenerService(ctx)
		}
		if partitionFlag {
			housekeeper.DeletePartitions(ctx)
		}
		if correlateFlag {
			if err := housekeeper.RunCorrelator(ctx); err != nil {
				fmt.Println("hcp correlator cycle failed:", err)
			}
		}
	},
}

func init() {
	rootCmd.AddCommand(startCmd)
	startCmd.AddCommand(processorCmd)
	startCmd.AddCommand(recommendationPollerCmd)
	startCmd.AddCommand(apiCmd)
	startCmd.AddCommand(houseKeeperCmd)

	// Bool, not BoolVar: the Run above reads the flags through GetBool, so
	// package-level variables would be written by parsing and never read —
	// dead state that can silently diverge from the flag it mirrors
	// (#1173, V21-LEG4-S38-01).
	houseKeeperCmd.Flags().Bool("sources", false, "starts sources listener service")
	houseKeeperCmd.Flags().Bool("partitions", false, "deletes older partitions")
	houseKeeperCmd.Flags().Bool("correlate", false, "runs one thin-correlator cycle (#646)")
	houseKeeperCmd.MarkFlagsOneRequired("sources", "partitions", "correlate")
	houseKeeperCmd.MarkFlagsMutuallyExclusive("sources", "partitions", "correlate")
}
