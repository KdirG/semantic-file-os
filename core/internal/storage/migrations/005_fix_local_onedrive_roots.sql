-- Ensure local drive paths (e.g. C:\Users\...\OneDrive\Desktop) are not mistakenly flagged as network shares

UPDATE watched_roots
SET is_network = 0
WHERE is_network = 1
  AND path NOT LIKE '\\%';
