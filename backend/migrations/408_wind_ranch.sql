-- The shop is one row. Only purchases and operator edits need an exclusive lock.
CREATE TABLE ranch_shop (
    id smallint PRIMARY KEY CHECK (id = 1),
    public_access boolean NOT NULL DEFAULT false,
    settings jsonb NOT NULL,
    version bigint NOT NULL DEFAULT 1,
    edited_by bigint REFERENCES users(id),
    stock_revision bigint NOT NULL DEFAULT 0,
    week_start date NOT NULL DEFAULT '1970-01-05',
    reserved_cents bigint NOT NULL DEFAULT 0 CHECK (reserved_cents >= 0)
);
INSERT INTO ranch_shop(id, settings) VALUES (1, '{
    "budget":300,
    "rules":{"payout":50,"weekly":2,"exchange":false,"message":"","bake":120,"tide":4,"wood":2,"seed":8},
    "goods":[
        {"kind":"ticket","name":"Astra 五折卡","model":"gpt-6.3-astra","price":300,"stock":100,"rate":5,"cap":3,"hours":24,"validHours":168,"on":true},
        {"kind":"land","name":"海风奶牛场","price":400,"on":true},
        {"kind":"bot","name":"收获小管家","price":100,"on":true},
        {"kind":"wheat","name":"麦田加速肥","price":20,"on":true}
    ]
}'::jsonb);

CREATE TABLE ranch_players (
    user_id bigint PRIMARY KEY REFERENCES users(id),
    version bigint NOT NULL CHECK (version > 0),
    state jsonb NOT NULL,
    updated_at timestamptz NOT NULL DEFAULT now()
);
CREATE TABLE ranch_purchases (
    id bigserial PRIMARY KEY,
    user_id bigint NOT NULL REFERENCES users(id),
    player_version bigint NOT NULL,
    product integer NOT NULL,
    name text NOT NULL,
    points integer NOT NULL CHECK (points > 0),
    card_id bigint UNIQUE REFERENCES model_cards(id),
    created_at timestamptz NOT NULL DEFAULT now(),
    UNIQUE(user_id, player_version)
);
CREATE INDEX ranch_issued ON ranch_purchases(id DESC) WHERE card_id IS NOT NULL;
