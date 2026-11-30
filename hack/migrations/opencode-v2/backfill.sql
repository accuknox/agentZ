BEGIN IMMEDIATE;
WITH source AS (
 SELECT p.message_id,
        json_extract(p.data, '$.metadata."agentz.dev/actor"') AS actor,
        json_extract(p.data, '$.metadata."agentz.dev/input-id"') AS input_id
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
   CASE WHEN source.actor IS NOT NULL THEN json_object('agentz.dev/actor', source.actor) ELSE '{}' END,
   CASE WHEN source.input_id IS NOT NULL THEN json_object('agentz.dev/input-id', source.input_id) ELSE '{}' END)))
FROM source
WHERE m.id = source.message_id AND m.type IN ('user', 'synthetic');
COMMIT;
