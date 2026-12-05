CREATE EXTENSION IF NOT EXISTS btree_gist;

CREATE TABLE resources (
    id   bigserial PRIMARY KEY,
    name text NOT NULL,
    type text NOT NULL CHECK (type IN ('room', 'table', 'hotel_room'))
);

CREATE TABLE reservations (
    id          bigserial PRIMARY KEY,
    resource_id bigint    NOT NULL REFERENCES resources (id),
    customer    text      NOT NULL,
    period      tstzrange NOT NULL CHECK (NOT isempty(period)),
    created_at  timestamptz NOT NULL DEFAULT now(),
    -- запрет двойного бронирования: один ресурс, пересекающиеся интервалы
    EXCLUDE USING gist (resource_id WITH =, period WITH &&)
);

INSERT INTO resources (name, type) VALUES
    ('Переговорка «Альфа»', 'room'),
    ('Переговорка «Бета»',  'room'),
    ('Столик у окна',       'table'),
    ('Столик на террасе',   'table'),
    ('Номер 101',           'hotel_room');
