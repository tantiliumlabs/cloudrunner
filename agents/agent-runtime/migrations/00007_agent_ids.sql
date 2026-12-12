-- +goose Up
-- Agents are now identified by the id in their agents/<id>/agent.yaml.
-- Records written before keep their meaning under the new IDs.
CREATE TEMP TABLE agent_id_map (old_id TEXT PRIMARY KEY, new_id TEXT NOT NULL) ON COMMIT DROP;
INSERT INTO agent_id_map VALUES
    ('sre_orchestrator',   'sre-orchestrator'),
    ('security_auditor',   'security-auditor'),
    ('cost_optimizer',     'cost-optimizer'),
    ('incident_responder', 'incident-responder'),
    ('node_ops',           'node-operations'),
    ('load_test_analyst',  'load-test-analyst'),
    ('app_advisor',        'app-advisor');

UPDATE agents.runs r      SET agent_type = m.new_id FROM agent_id_map m WHERE r.agent_type = m.old_id;
UPDATE agents.approvals a SET agent_type = m.new_id FROM agent_id_map m WHERE a.agent_type = m.old_id;
UPDATE agents.llm_usage u SET agent_type = m.new_id FROM agent_id_map m WHERE u.agent_type = m.old_id;
-- The sidebar chat is the platform-assistant agent.
UPDATE agents.llm_usage SET agent_type = 'platform-assistant' WHERE agent_type = 'chat' AND kind = 'chat';

-- +goose Down
CREATE TEMP TABLE agent_id_map (old_id TEXT PRIMARY KEY, new_id TEXT NOT NULL) ON COMMIT DROP;
INSERT INTO agent_id_map VALUES
    ('sre_orchestrator',   'sre-orchestrator'),
    ('security_auditor',   'security-auditor'),
    ('cost_optimizer',     'cost-optimizer'),
    ('incident_responder', 'incident-responder'),
    ('node_ops',           'node-operations'),
    ('load_test_analyst',  'load-test-analyst'),
    ('app_advisor',        'app-advisor');

UPDATE agents.runs r      SET agent_type = m.old_id FROM agent_id_map m WHERE r.agent_type = m.new_id;
UPDATE agents.approvals a SET agent_type = m.old_id FROM agent_id_map m WHERE a.agent_type = m.new_id;
UPDATE agents.llm_usage u SET agent_type = m.old_id FROM agent_id_map m WHERE u.agent_type = m.new_id;
UPDATE agents.llm_usage SET agent_type = 'chat' WHERE agent_type = 'platform-assistant' AND kind = 'chat';
