INSERT INTO notification_code_definitions (code, name, severity, description) VALUES
    (78, 'GPU_MULTI_DEVICE', 'INFO', 'Workload requests more than one GPU — MIG and profile recommendations are per device; review GPU count and per-device utilization')
ON CONFLICT (code) DO UPDATE SET
    name = EXCLUDED.name,
    severity = EXCLUDED.severity,
    description = EXCLUDED.description;
