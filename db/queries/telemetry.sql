-- Queries owned by the telemetry module.

-- name: InsertServerSample :exec
INSERT INTO server_metrics (server_id, sampled_at, cpu_percent, memory_used_bytes, memory_total_bytes, disk_used_bytes, disk_total_bytes)
VALUES (@server_id, @sampled_at, @cpu_percent, @memory_used_bytes, @memory_total_bytes, @disk_used_bytes, @disk_total_bytes)
ON CONFLICT (server_id, sampled_at) DO NOTHING;

-- name: LatestServerSample :one
SELECT * FROM server_metrics WHERE server_id = @server_id ORDER BY sampled_at DESC LIMIT 1;

-- name: ServerSeries :many
-- Averages samples into buckets of step_seconds, oldest first.
SELECT to_timestamp(floor(extract(epoch FROM sampled_at) / @step_seconds::bigint) * @step_seconds::bigint)::timestamptz AS bucket,
       avg(cpu_percent)::float8 AS cpu_percent,
       avg(memory_used_bytes)::bigint AS memory_used_bytes,
       avg(memory_total_bytes)::bigint AS memory_total_bytes,
       avg(disk_used_bytes)::bigint AS disk_used_bytes,
       avg(disk_total_bytes)::bigint AS disk_total_bytes
FROM server_metrics
WHERE server_id = @server_id AND sampled_at >= @from_time::timestamptz AND sampled_at <= @to_time::timestamptz
GROUP BY 1
ORDER BY 1;

-- name: DeleteServerSamplesBefore :execrows
DELETE FROM server_metrics WHERE sampled_at < @before;

-- name: DeleteApplicationSamplesBefore :execrows
DELETE FROM application_metrics WHERE sampled_at < @before;
