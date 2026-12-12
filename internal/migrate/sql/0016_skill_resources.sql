CREATE TABLE skill_resources (
    revision_id bigint NOT NULL REFERENCES definition_revisions (id),
    path        text   NOT NULL,
    content     text   NOT NULL,
    PRIMARY KEY (revision_id, path)
);

CREATE TRIGGER skill_resources_immutable BEFORE UPDATE OR DELETE ON skill_resources
    FOR EACH ROW EXECUTE FUNCTION forbid_change();
