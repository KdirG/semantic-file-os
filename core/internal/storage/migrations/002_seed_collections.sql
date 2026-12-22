-- Default Virtual Semantic Collections (Seed Data)

INSERT OR IGNORE INTO virtual_collections (name, kind, seed_query, threshold, created_at) VALUES
    ('Faturalar',               'semantic_rule', 'fatura, e-fatura, makbuz, KDV, fiş, ödeme dekontu, vergi, tutar, invoice, receipt', 0.72, unixepoch()),
    ('Sözleşmeler',             'semantic_rule', 'sözleşme, kira sözleşmesi, taahhütname, protokol, gizlilik sözleşmesi, NDA, depozito, taraflar, madde, contract, agreement', 0.72, unixepoch()),
    ('Raporlar',                'semantic_rule', 'rapor, analiz, özet, çeyrek, yıllık rapor, denetim, istatistik, performans, bulgular, report, analysis', 0.72, unixepoch()),
    ('Projeler & Sunumlar',     'semantic_rule', 'proje, yol haritası, mimari, tasarım, gereksinim, teklif, sunum, sprint, teknik doküman, proposal, specification', 0.72, unixepoch()),
    ('Finans & Banka',          'semantic_rule', 'banka, hesap özeti, ekstre, havale, EFT, bilanço, gelir tablosu, bütçe, kredi, statement, finance', 0.72, unixepoch()),
    ('İK & Özgeçmişler',        'semantic_rule', 'özgeçmiş, CV, bordro, izin formu, işe alım, performans değerlendirme, eğitim, deneyim, resume, HR', 0.72, unixepoch()),
    ('Resmi & Kimlik Belgeleri','semantic_rule', 'kimlik, pasaport, ehliyet, diploma, ikametgah, sigorta poliçesi, ruhsat, vekaletname, resmi belge, certificate', 0.72, unixepoch()),
    ('Notlar & Araştırma',      'semantic_rule', 'notlar, toplantı notu, ders notu, araştırma, makale, özet, fikirler, checklist, notes, research', 0.72, unixepoch());
