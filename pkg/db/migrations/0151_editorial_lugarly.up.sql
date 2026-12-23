-- +goose Up
-- +goose StatementBegin

-- The daily board's author card and description, seeded in 0120, are read by
-- everyone. The username and email stay: they are identifiers.
UPDATE users SET display_name = 'Lugarly Editorial'
WHERE id = '00000000-0000-0000-0000-000000000001' AND display_name = 'Loci Editorial';

UPDATE boards SET description = 'One seasonal city worth considering, published by Lugarly every day.'
WHERE id = '00000000-0000-0000-0000-000000000010'
  AND description = 'One seasonal city worth considering, published by Loci every day.';

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
UPDATE users SET display_name = 'Loci Editorial'
WHERE id = '00000000-0000-0000-0000-000000000001' AND display_name = 'Lugarly Editorial';

UPDATE boards SET description = 'One seasonal city worth considering, published by Loci every day.'
WHERE id = '00000000-0000-0000-0000-000000000010'
  AND description = 'One seasonal city worth considering, published by Lugarly every day.';
-- +goose StatementEnd
