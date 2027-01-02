// Package plugins ensures all built-in production plugins are registered via init().
// ADR-0001: Native Go recommendation engine over Kruize for production workloads.
// The example plugin is intentionally excluded here; it exists solely as an authoring
// template for developers and should only be imported explicitly in tests.
//
// Registration is split into one import_<name>.go file per production plugin so
// build tags can compile a subset. The container and namespace files are
// unconditional and call plugin.MarkAggregatorLinked(); the remaining files are
// excluded by the ros_plugins_minimal tag unless their ros_plugin_<name> tag is
// set.
package plugins
