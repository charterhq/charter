-- +goose Up
-- The last migration a build has to know to work with this database: the migrations after it only added. A build
-- that knows less does not start. Raised by the migration that removes what earlier builds use, together with
-- migrations.Oldest. One row, of the installation.
CREATE TABLE core_schema (
    one    boolean PRIMARY KEY DEFAULT true CHECK (one),
    oldest bigint NOT NULL
);
INSERT INTO core_schema (oldest) VALUES (69);

-- +goose Down
DROP TABLE core_schema;
