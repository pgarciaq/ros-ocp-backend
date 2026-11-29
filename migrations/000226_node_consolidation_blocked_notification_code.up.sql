INSERT INTO notification_code_definitions (code, name, severity, description) VALUES
    (91, 'NODE_CONSOLIDATION_BLOCKED', 'INFO', 'Fleet consolidation withheld — the remaining nodes cannot be shown to absorb this node''s pods'' peak requests and pod slots')
ON CONFLICT (code) DO UPDATE SET
    name = EXCLUDED.name,
    severity = EXCLUDED.severity,
    description = EXCLUDED.description;
