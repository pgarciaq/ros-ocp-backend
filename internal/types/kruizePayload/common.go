package kruizePayload

import (
	"strconv"
	"time"
)

type kubernetesObject struct {
	K8stype    string      `json:"type,omitempty"`
	Name       string      `json:"name,omitempty"`
	Namespace  string      `json:"namespace,omitempty"`
	Containers []container `json:"containers,omitempty"`
}

type container struct {
	Container_image_name string         `json:"container_image_name,omitempty"`
	Container_name       string         `json:"container_name,omitempty"`
	Metrics              []Metric       `json:"metrics,omitempty"`
	Recommendations      Recommendation `json:"recommendations"`
}

type Metric struct {
	Name    string `json:"name,omitempty"`
	Results Result `json:"results"`
}

type Result struct {
	Aggregation_info AggregatedData `json:"aggregation_info,omitzero"`
}

type AggregatedData struct {
	Min    string `json:"min,omitempty"`
	Max    string `json:"max,omitempty"`
	Sum    string `json:"sum,omitempty"`
	Avg    string `json:"avg,omitempty"`
	Format string `json:"format,omitempty"`
}

type Recommendation struct {
	Version       string                        `json:"version,omitempty"`
	Data          map[string]RecommendationData `json:"data,omitempty"`
	Notifications map[string]Notification       `json:"notifications,omitempty"`
}

type Notification struct {
	NotifyType string `json:"type,omitempty"`
	Message    string `json:"message,omitempty"`
	Code       int    `json:"code,omitempty"`
}

type RecommendationEngineObject struct {
	/*
		Following fields/features from Kruize are at their nascent stages
		PodsCount       int                     `json:"pods_count,omitempty"`
		ConfidenceLevel float64                 `json:"confidence_level,omitempty"`
	*/
	Config        ConfigObject            `json:"config,omitempty"`
	Variation     ConfigObject            `json:"variation,omitempty"`
	Notifications map[string]Notification `json:"notifications"`
}

type RecommendationData struct {
	Notifications       map[string]Notification `json:"notifications,omitempty"`
	MonitoringEndTime   time.Time               `json:"monitoring_end_time,omitempty"`
	Current             ConfigObject            `json:"current,omitempty"`
	RecommendationTerms Term                    `json:"recommendation_terms,omitempty"`
}

type RecommendationTerm struct {
	DurationInHours       float64                 `json:"duration_in_hours,omitempty"`
	Notifications         map[string]Notification `json:"notifications,omitempty"`
	MonitoringStartTime   time.Time               `json:"monitoring_start_time,omitempty"`
	RecommendationEngines *struct {
		Cost        RecommendationEngineObject `json:"cost,omitempty"`
		Performance RecommendationEngineObject `json:"performance,omitempty"`
	} `json:"recommendation_engines,omitempty"`
	Plots *Plot `json:"plots,omitempty"`
}

type Plot struct {
	DataPoints int                  `json:"datapoints,omitempty"`
	PlotsData  map[string]PlotsData `json:"plots_data,omitempty"`
}

type PlotsData struct {
	CpuUsage    *BoxPlotDetails `json:"cpuUsage,omitempty"`
	MemoryUsage *BoxPlotDetails `json:"memoryUsage,omitempty"`
}

type BoxPlotDetails struct {
	Min    float64 `json:"min,omitempty"`
	Q1     float64 `json:"q1,omitempty"`
	Median float64 `json:"median,omitempty"`
	Q3     float64 `json:"q3,omitempty"`
	Max    float64 `json:"max,omitempty"`
	Format string  `json:"format,omitempty"`
}

type Term struct {
	Short_term  RecommendationTerm `json:"short_term"`
	Medium_term RecommendationTerm `json:"medium_term"`
	Long_term   RecommendationTerm `json:"long_term,omitempty"`
}

type ConfigObject struct {
	Limits   recommendedConfig `json:"limits,omitempty"`
	Requests recommendedConfig `json:"requests,omitempty"`
}

type recommendedConfig struct {
	Cpu    recommendedValues `json:"cpu,omitempty"`
	Memory recommendedValues `json:"memory,omitempty"`
}

type recommendedValues struct {
	Amount float64 `json:"amount,omitempty"`
	Format string  `json:"format,omitempty"`
}

func AssertAndConvertToString(data interface{}) string {
	if metric, ok := data.(float64); ok {
		return strconv.FormatFloat(metric, 'f', -1, 64)
	}
	if metric, ok := data.(int); ok {
		return strconv.Itoa(metric)
	}
	if metric, ok := data.(string); ok {
		return metric
	}
	return ""
}
