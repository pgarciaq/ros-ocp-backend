-- Version-242-only seed for #1233 migration tests.
-- Do not reference used_semantics, used_input_mask, capacity_complete, or the
-- recommendation-set object_count columns: none exists at version 242.
-- Three generations per table make zero, positive, and NULL distinguishable.

INSERT INTO daily_namespace_quota_digests (
    id, org_id, cluster_uuid, namespace, quota_name, report_date,
    cpu_request_hard, cpu_request_used,
    cpu_limit_hard, cpu_limit_used,
    memory_request_hard, memory_request_used,
    memory_limit_hard, memory_limit_used,
    storage_request_hard, storage_request_used,
    pods_hard, pods_used,
    object_count_hard, object_count_used
) VALUES
    (1233001, 'org-legacy', '11111111-1111-1111-1111-111111111111', 'ns-zero', 'quota-a', DATE '2026-12-01',
     1000, 0, 2000, 0, 3000, 0, 4000, 0, 5000, 0, 6, 0, 7, 0),
    (1233002, 'org-legacy', '11111111-1111-1111-1111-111111111111', 'ns-positive', 'quota-a', DATE '2026-12-02',
     1000, 101, 2000, 202, 3000, 303, 4000, 404, 5000, 505, 6, 6, 7, 7),
    (1233003, 'org-legacy', '11111111-1111-1111-1111-111111111111', 'ns-null', 'quota-a', DATE '2026-12-03',
     1000, NULL, 2000, NULL, 3000, NULL, 4000, NULL, 5000, NULL, 6, NULL, 7, NULL);

INSERT INTO daily_cluster_quota_digests (
    id, org_id, cluster_uuid, cluster_quota_name, report_date,
    cpu_request_hard, cpu_request_used,
    cpu_limit_hard, cpu_limit_used,
    memory_request_hard, memory_request_used,
    memory_limit_hard, memory_limit_used,
    storage_request_hard, storage_request_used,
    pods_hard, pods_used,
    object_count_hard, object_count_used
) VALUES
    (1233001, 'org-legacy', '11111111-1111-1111-1111-111111111111', 'cluster-quota-a', DATE '2026-12-01',
     1100, 0, 2100, 0, 3100, 0, 4100, 0, 5100, 0, 16, 0, 17, 0),
    (1233002, 'org-legacy', '11111111-1111-1111-1111-111111111111', 'cluster-quota-a', DATE '2026-12-02',
     1100, 111, 2100, 212, 3100, 313, 4100, 414, 5100, 515, 16, 16, 17, 17),
    (1233003, 'org-legacy', '11111111-1111-1111-1111-111111111111', 'cluster-quota-a', DATE '2026-12-03',
     1100, NULL, 2100, NULL, 3100, NULL, 4100, NULL, 5100, NULL, 16, NULL, 17, NULL);

INSERT INTO quota_recommendation_sets (
    id, org_id, cluster_uuid, namespace, quota_name,
    cpu_request_hard_millicores, cpu_request_used_millicores,
    cpu_limit_hard_millicores, cpu_limit_used_millicores,
    memory_request_hard_bytes, memory_request_used_bytes,
    memory_limit_hard_bytes, memory_limit_used_bytes,
    storage_request_hard_bytes, storage_request_used_bytes,
    pods_hard, pods_used,
    recommendation_type, risk_level
) VALUES
    (1233001, 'org-legacy', '11111111-1111-1111-1111-111111111111', 'ns-zero', 'quota-a',
     1200, 0, 2200, 0, 3200, 0, 4200, 0, 5200, 0, 26, 0, 'raise', 'high'),
    (1233002, 'org-legacy', '11111111-1111-1111-1111-111111111111', 'ns-positive', 'quota-a',
     1200, 121, 2200, 222, 3200, 323, 4200, 424, 5200, 525, 26, 26, 'raise', 'high'),
    (1233003, 'org-legacy', '11111111-1111-1111-1111-111111111111', 'ns-null', 'quota-a',
     1200, NULL, 2200, NULL, 3200, NULL, 4200, NULL, 5200, NULL, 26, NULL, 'none', 'none');

INSERT INTO cluster_quota_recommendation_sets (
    id, org_id, cluster_uuid, cluster_quota_name,
    cpu_request_hard, cpu_request_used,
    cpu_limit_hard, cpu_limit_used,
    memory_request_hard, memory_request_used,
    memory_limit_hard, memory_limit_used,
    storage_request_hard, storage_request_used,
    pods_hard, pods_used,
    recommendation_type, risk_level
) VALUES
    (1233001, 'org-legacy', '11111111-1111-1111-1111-111111111111', 'cluster-quota-a',
     1300, 0, 2300, 0, 3300, 0, 4300, 0, 5300, 0, 36, 0, 'raise', 'high'),
    (1233002, 'org-legacy', '11111111-1111-1111-1111-111111111111', 'cluster-quota-b',
     1300, 131, 2300, 232, 3300, 333, 4300, 434, 5300, 535, 36, 36, 'raise', 'high'),
    (1233003, 'org-legacy', '11111111-1111-1111-1111-111111111111', 'cluster-quota-c',
     1300, NULL, 2300, NULL, 3300, NULL, 4300, NULL, 5300, NULL, 36, NULL, 'none', 'none');

INSERT INTO quota_recommendation_history (
    id, org_id, cluster_uuid, namespace, recommendation_type, risk_level,
    current_used, recorded_at
) VALUES
    (1233001, 'org-legacy', '11111111-1111-1111-1111-111111111111', 'ns-zero', 'raise', 'high', 0, TIMESTAMPTZ '2026-12-01 00:00:00+00'),
    (1233002, 'org-legacy', '11111111-1111-1111-1111-111111111111', 'ns-positive', 'raise', 'high', 141, TIMESTAMPTZ '2026-12-02 00:00:00+00'),
    (1233003, 'org-legacy', '11111111-1111-1111-1111-111111111111', 'ns-null', 'none', 'none', NULL, TIMESTAMPTZ '2026-12-03 00:00:00+00');

INSERT INTO cluster_quota_recommendation_history (
    id, org_id, cluster_uuid, cluster_quota_name, resource,
    recommendation_type, risk_level, current_used, recorded_at
) VALUES
    (1233001, 'org-legacy', '11111111-1111-1111-1111-111111111111', 'cluster-quota-a', 'cpu_request',
     'raise', 'high', 0, TIMESTAMPTZ '2026-12-01 00:00:00+00'),
    (1233002, 'org-legacy', '11111111-1111-1111-1111-111111111111', 'cluster-quota-b', 'cpu_request',
     'raise', 'high', 151, TIMESTAMPTZ '2026-12-02 00:00:00+00'),
    (1233003, 'org-legacy', '11111111-1111-1111-1111-111111111111', 'cluster-quota-c', 'cpu_request',
     'none', 'none', NULL, TIMESTAMPTZ '2026-12-03 00:00:00+00');

INSERT INTO namespace_metric_samples_staging (
    run_id, manifest_id, org_id, cluster_uuid, namespace,
    bucket_date, schedule_type, interval_start,
    cpu_request_used_mc, cpu_limit_used_mc,
    memory_request_used_bytes, memory_limit_used_bytes,
    storage_request_used_bytes, pods_used, object_count_used
) VALUES
    ('22222222-2222-2222-2222-222222222222', 'manifest-zero', 'org-legacy',
     '11111111-1111-1111-1111-111111111111', 'ns-zero',
     DATE '2026-12-01', 'daily', TIMESTAMPTZ '2026-12-01 00:00:00+00',
     0, 0, 0, 0, 0, 0, 0),
    ('22222222-2222-2222-2222-222222222222', 'manifest-positive', 'org-legacy',
     '11111111-1111-1111-1111-111111111111', 'ns-positive',
     DATE '2026-12-02', 'daily', TIMESTAMPTZ '2026-12-02 00:00:00+00',
     161, 262, 363, 464, 565, 6, 7);
