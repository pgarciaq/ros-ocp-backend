package logging

import (
	"fmt"
	"io"
	"os"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go/aws"             //nolint:staticcheck // SA1019: v1 required by platform-go-middlewares cloudwatch hook API
	"github.com/aws/aws-sdk-go/aws/credentials" //nolint:staticcheck // SA1019: v1 required by platform-go-middlewares cloudwatch hook API
	lc "github.com/redhatinsights/platform-go-middlewares/logging/cloudwatch"
	"github.com/sirupsen/logrus"

	"github.com/redhatinsights/ros-ocp-backend/internal/config"
	"github.com/redhatinsights/ros-ocp-backend/internal/types"
)

var (
	initOnce  sync.Once
	logger    *logrus.Logger
	rootEntry *logrus.Entry

	outMu      sync.Mutex
	pendingOut io.Writer // applied at init when set early (cmd/robne, #904)
)

// SetOutput redirects the process's log output. The server never calls it —
// the daemon keeps the stdout default so container runtimes collect logs
// from stdout. cmd/robne calls it with os.Stderr at startup: the CLI's
// stdout is a payload stream (`--format json > recs.json` must parse as one
// document, #904). Safe before or after the first GetLogger: an early call
// is applied at init; a late call swaps the live logger.
func SetOutput(w io.Writer) {
	outMu.Lock()
	defer outMu.Unlock()
	pendingOut = w
	if logger != nil {
		logger.Out = w
	}
}

func initLogger() {
	logger = logrus.New()
	cfg := config.GetConfig()
	var logLevel logrus.Level

	switch cfg.LogLevel {
	case "TRACE":
		logLevel = logrus.TraceLevel
	case "DEBUG":
		logLevel = logrus.DebugLevel
	case "ERROR":
		logLevel = logrus.ErrorLevel
	default:
		logLevel = logrus.InfoLevel
	}

	if cfg.LogFormatter == "text" {
		logger.Formatter = &logrus.TextFormatter{}
	} else {
		logger.Formatter = &logrus.JSONFormatter{}
	}

	logger.Level = logLevel
	logger.Out = os.Stdout
	if pendingOut != nil {
		logger.Out = pendingOut
	}
	logger.ReportCaller = true

	if cfg.CwAccessKey != "" {
		awsCfg := &aws.Config{
			Region:      aws.String(cfg.CwRegion),
			Credentials: credentials.NewStaticCredentials(cfg.CwAccessKey, cfg.CwSecretKey, ""),
		}
		hook, err := lc.NewBatchingHook(cfg.CwLogGroup, cfg.CwLogStream, awsCfg, 10*time.Second)
		if err != nil {
			_, _ = fmt.Fprintln(os.Stderr, "CloudWatch log setup:", err)
		} else {
			logger.Hooks.Add(hook)
		}
	}
	rootEntry = logger.WithField("service", cfg.ServiceName)
}

func GetLogger() *logrus.Entry {
	// Some packages obtain the logger before main. Initializing it must
	// not write to stdout before a command has selected its output stream.
	initOnce.Do(initLogger)
	return rootEntry
}

// Set_request_details returns a request-scoped logger; it does not mutate any package-level logger.
// Callers must assign the return value (for example, log = logging.Set_request_details(...)) so subsequent
// logs include Kafka metadata. This is internal diagnostics only; HTTP response bodies and OpenAPI contracts
// are unaffected.
func Set_request_details(data types.KafkaMsg) *logrus.Entry {
	fields := logrus.Fields{
		"request_id":    data.Request_id,
		"account":       data.Metadata.Account,
		"org_id":        data.Metadata.Org_id,
		"source_id":     data.Metadata.Source_id,
		"cluster_uuid":  data.Metadata.Cluster_uuid,
		"cluster_alias": data.Metadata.Cluster_alias,
	}
	if data.Metadata.Manifest_id != "" {
		fields["manifest_id"] = data.Metadata.Manifest_id
	}
	return GetLogger().WithFields(fields)
}

// Set_request_details_recommendations returns a request-scoped logger for poller messages (same contract as
// Set_request_details: capture the return value; no HTTP/API surface impact).
func Set_request_details_recommendations(data types.RecommendationKafkaMsg) *logrus.Entry {
	return GetLogger().WithFields(logrus.Fields{
		"request_id":         data.Request_id,
		"org_id":             data.Metadata.Org_id,
		"workload_id":        data.Metadata.Workload_id,
		"max_endtime_report": data.Metadata.Max_endtime_report,
		"experiment_name":    data.Metadata.Experiment_name,
	})
}

// ForOrg returns a logger scoped to an organization and cluster — use in pipeline/engine code
// where a full KafkaMsg is not available.
func ForOrg(orgID, clusterUUID string) *logrus.Entry {
	return GetLogger().WithFields(logrus.Fields{
		"org_id":       orgID,
		"cluster_uuid": clusterUUID,
	})
}

// ForOrgOnly returns a logger scoped to an organization — use in API handlers where
// cluster context is not yet known.
func ForOrgOnly(orgID string) *logrus.Entry {
	return GetLogger().WithFields(logrus.Fields{
		"org_id": orgID,
	})
}

// ForRequest returns a logger scoped to an API request — includes org_id and request_id
// for correlation with access logs. There is no distributed tracing; these
// fields are the correlation mechanism (logs-only observability).
func ForRequest(orgID, requestID string) *logrus.Entry {
	return GetLogger().WithFields(logrus.Fields{
		"org_id":     orgID,
		"request_id": requestID,
	})
}
