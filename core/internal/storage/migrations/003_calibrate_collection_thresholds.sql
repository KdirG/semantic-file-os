-- Calibrate virtual_collections thresholds for multilingual-e5-small cosine distribution
-- (Turkish baseline ~0.80-0.84; true semantic matches >= 0.85)

UPDATE virtual_collections
SET threshold = 0.85
WHERE kind = 'semantic_rule'
  AND threshold < 0.85;
