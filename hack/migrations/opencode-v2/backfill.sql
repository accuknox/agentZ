BEGIN IMMEDIATE;
WITH source AS (
 SELECT p.message_id,
        p.data -> '$.metadata."agentz.dev/actor"' AS actor,
        p.data -> '$.metadata."agentz.dev/input-id"' AS input_id
 FROM part p
 WHERE json_extract(p.data, '$.type') = 'text'
   AND (json_type(p.data, '$.metadata."agentz.dev/actor"') IS NOT NULL
     OR json_type(p.data, '$.metadata."agentz.dev/input-id"') IS NOT NULL)
   AND p.id = (
     SELECT p2.id FROM part p2
     WHERE p2.message_id = p.message_id AND json_extract(p2.data, '$.type') = 'text'
       AND (json_type(p2.data, '$.metadata."agentz.dev/actor"') IS NOT NULL
         OR json_type(p2.data, '$.metadata."agentz.dev/input-id"') IS NOT NULL)
     ORDER BY p2.time_created, p2.id LIMIT 1
   )
)
UPDATE session_message AS m
SET data = json_set(m.data, '$.metadata',
 json_patch(coalesce(json_extract(m.data, '$.metadata'), '{}'),
  json_patch(
   CASE WHEN source.actor IS NOT NULL THEN json_object('agentz.dev/actor', json(source.actor)) ELSE '{}' END,
   CASE WHEN source.input_id IS NOT NULL THEN json_object('agentz.dev/input-id', json(source.input_id)) ELSE '{}' END)))
FROM source
WHERE m.id = source.message_id AND m.type IN ('user', 'synthetic');

-- OpenCode moves a v1 prompt's attachment parts into a synthetic message after
-- it. Fold them back into the prompt the way the gateway sends v2 prompts:
-- attached_file blocks ahead of the typed text, listed in metadata.
CREATE TEMP TABLE attachment AS
SELECT message_id,
       json_group_array(json(data -> '$.metadata.agentz_attachment') ORDER BY id) AS files,
       group_concat(data ->> '$.text', char(10, 10) ORDER BY id) AS blocks
FROM part
WHERE json_type(data, '$.metadata.agentz_attachment') = 'object'
GROUP BY message_id;
DELETE FROM session_message AS s
WHERE s.type = 'synthetic' AND EXISTS (
 SELECT 1 FROM attachment a JOIN session_message u ON u.id = a.message_id
 WHERE u.type = 'user' AND u.session_id = s.session_id AND s.seq = u.seq + 1 AND s.data ->> '$.text' = a.blocks
   AND json_type(u.data, '$.metadata."agentz.dev/attachments"') IS NULL);
UPDATE session_message AS m
SET data = json_set(m.data, '$.text', a.blocks || char(10, 10) || (m.data ->> '$.text'),
 '$.metadata."agentz.dev/attachments"', json(a.files))
FROM attachment a
WHERE m.id = a.message_id AND m.type = 'user' AND json_type(m.data, '$.metadata."agentz.dev/attachments"') IS NULL;
COMMIT;
