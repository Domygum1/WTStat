-- MySQL 8+. Match the time zone selected on the WTStat page.
-- UTC: '+00:00', Beijing: '+08:00', Chicago standard time: '-06:00'.
WITH RECURSIVE settings AS (
    SELECT '+00:00' AS time_zone
),
time_slots AS (
    SELECT 0 AS start_hour
    UNION ALL
    SELECT start_hour + 2 FROM time_slots WHERE start_hour < 22
),
candidate_matches AS (
    SELECT DISTINCT sid
    FROM wtstat_all.samples
    WHERE mode = 'air' AND squad_br BETWEEN 14.2999 AND 14.3001
),
match_rows AS (
    SELECT s.sid, s.uid, s.party_key, s.squad_countries,
           s.squad_br * 10 AS squad_br_x10,
           COALESCE(r.match_br, s.match_br) * 10 AS match_br_x10
    FROM candidate_matches AS c
    JOIN wtstat_all.samples AS s ON s.sid = c.sid
    JOIN wtstat_all.replays AS r ON r.sid = c.sid
    WHERE s.mode = 'air'
      AND s.squad_br BETWEEN 13.2999 AND 15.0001
),
ticks AS (
    SELECT sid, uid, party_key, squad_countries,
           ROUND(squad_br_x10) AS squad_tick,
           ROUND(match_br_x10) AS match_tick
    FROM match_rows
    WHERE ABS(squad_br_x10 - ROUND(squad_br_x10)) <= 0.001
      AND ABS(match_br_x10 - ROUND(match_br_x10)) <= 0.001
),
eligible AS (
    SELECT sid, uid, party_key, squad_countries, squad_tick, match_tick
    FROM ticks
    WHERE match_tick IN (143, 147, 150)
      AND squad_tick BETWEEN match_tick - 10 AND match_tick
      AND MOD(squad_tick, 10) IN (0, 3, 7)
),
match_floors AS (
    SELECT sid, match_tick, MIN(squad_tick) AS floor_tick
    FROM eligible
    GROUP BY sid, match_tick
),
parties AS (
    SELECT DISTINCT sid, match_tick,
           COALESCE(NULLIF(party_key, ''), CONCAT('solo:', uid)) AS party_id
    FROM eligible
    WHERE squad_tick = 143
      AND (NULLIF(party_key, '') IS NOT NULL OR TRIM(squad_countries) = '[]')
),
timed_parties AS (
    SELECT FLOOR(HOUR(CONVERT_TZ(
               STR_TO_DATE(REPLACE(SUBSTR(r.start_utc, 1, 19), 'T', ' '),
                           '%Y-%m-%d %H:%i:%s'),
               '+00:00', cfg.time_zone
           )) / 2.0) * 2 AS start_hour,
           -- At 14.3, both the 14.7 and the 15.0 ceilings use the match floor.
           CASE WHEN 143 - f.floor_tick >= 10 OR 143 - f.floor_tick IN (6, 7)
                THEN 1 ELSE 0 END AS is_leader
    FROM parties AS p
    JOIN match_floors AS f ON f.sid = p.sid AND f.match_tick = p.match_tick
    JOIN wtstat_all.replays AS r ON r.sid = p.sid
    CROSS JOIN settings AS cfg
    WHERE r.start_utc IS NOT NULL AND r.start_utc <> ''
),
slot_counts AS (
    SELECT start_hour,
           COUNT(*) AS sample_count,
           SUM(is_leader) AS leader_count
    FROM timed_parties
    GROUP BY start_hour
)
SELECT CONCAT(LPAD(t.start_hour, 2, '0'), ':00–',
              LPAD(t.start_hour + 2, 2, '0'), ':00') AS time_slot,
       COALESCE(c.sample_count, 0) AS sample_count,
       COALESCE(c.leader_count, 0) AS leader_count,
       ROUND(100.0 * c.leader_count / NULLIF(c.sample_count, 0), 2) AS leader_pct
FROM time_slots AS t
LEFT JOIN slot_counts AS c ON c.start_hour = t.start_hour
ORDER BY t.start_hour;
