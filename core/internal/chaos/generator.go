package chaos

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
)

type Mode string

const (
	ModeSmall Mode = "small"
	ModeFull  Mode = "full"
)

type SearchQueryCase struct {
	ID           int    `json:"id"`
	Query        string `json:"query"`
	ExpectedFile string `json:"expected_file"` // relative filename of ground-truth doc
	Category     string `json:"category"`
}

type GeneratedManifest struct {
	Mode              Mode              `json:"mode"`
	Seed              uint64            `json:"seed"`
	TotalFiles        int               `json:"total_files"`
	FakeProjectDir    string            `json:"fake_project_dir"`
	PlainCodeAppDir   string            `json:"plain_code_app_dir"`
	LockedFilePaths   []string          `json:"locked_file_paths"`
	LongPathFiles     []string          `json:"long_path_files"`
	ExactDupPairs     [][2]string       `json:"exact_dup_pairs"`
	TextlessImages    []string          `json:"textless_images"`
	SearchQueries     []SearchQueryCase `json:"search_queries"`
	HugeLogPath       string            `json:"huge_log_path,omitempty"`
}

// GenerateCorpus deterministically creates the chaos corpus inside sandbox.CorpusDir.
func GenerateCorpus(sb *Sandbox, mode Mode, seed uint64) (*GeneratedManifest, error) {
	if sb == nil || !sb.createdByMe {
		return nil, fmt.Errorf("gecersiz sandbox")
	}

	rng := rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15))
	m := &GeneratedManifest{
		Mode:            mode,
		Seed:            seed,
		FakeProjectDir:  filepath.Join(sb.CorpusDir, "fake-project"),
		PlainCodeAppDir: filepath.Join(sb.CorpusDir, "plain-code-app"),
	}

	writeDoc := func(relPath string, data []byte) (string, error) {
		full := filepath.Join(sb.CorpusDir, relPath)
		accessFull := toLongPath(full)
		parent := toLongPath(filepath.Dir(full))
		if err := os.MkdirAll(parent, 0o755); err != nil {
			return "", fmt.Errorf("mkdir %s: %w", relPath, err)
		}
		if err := os.WriteFile(accessFull, data, 0o644); err != nil {
			return "", fmt.Errorf("write %s: %w", relPath, err)
		}
		m.TotalFiles++
		return full, nil
	}

	// 1. Edge-case corrupted & tricky files
	edgeDir := "edge-cases"
	// 0-byte PDF
	if _, err := writeDoc(filepath.Join(edgeDir, "empty_0byte.pdf"), []byte{}); err != nil {
		return nil, err
	}
	// Encrypted PDF (minimal valid header + /Encrypt dictionary)
	encPDF := "%PDF-1.4\n1 0 obj << /Type /Catalog /Pages 2 0 R >> endobj\n2 0 obj << /Type /Pages /Count 0 >> endobj\n3 0 obj << /Filter /Standard /V 2 /R 3 /Length 128 /P -44 >> endobj\ntrailer << /Root 1 0 R /Encrypt 3 0 R >>\n%%EOF\n"
	if _, err := writeDoc(filepath.Join(edgeDir, "encrypted_secret.pdf"), []byte(encPDF)); err != nil {
		return nil, err
	}
	// Corrupt DOCX / ZIP (broken local file header + truncated bytes)
	if _, err := writeDoc(filepath.Join(edgeDir, "corrupt_broken.docx"), []byte("PK\x03\x04corrupt_zip_payload_truncated")); err != nil {
		return nil, err
	}
	if _, err := writeDoc(filepath.Join(edgeDir, "corrupt_archive.xlsx"), []byte("PK\x03\x04\x14\x00not_a_valid_xlsx_file")); err != nil {
		return nil, err
	}

	// Textless PNG images (solid color / geometric logo with zero text)
	for i := 1; i <= 5; i++ {
		pngBytes := makeSolidLogoPNG(256, 256, color.RGBA{
			R: uint8(40 + i*35),
			G: uint8(80 + i*20),
			B: uint8(180 - i*15),
			A: 255,
		})
		p, err := writeDoc(filepath.Join(edgeDir, fmt.Sprintf("logo_icon_%02d.png", i)), pngBytes)
		if err != nil {
			return nil, err
		}
		m.TextlessImages = append(m.TextlessImages, p)
	}

	// Exact BLAKE3 duplicates with different names
	for i := 1; i <= 4; i++ {
		body := fmt.Sprintf("2026-05-%02d tarihli kesin kopya test belgesi #%d. Kurum: Anadolu Lojistik A.S. Tutar: %d TL.", i, i, 12500+i*1000)
		p1, err := writeDoc(filepath.Join("duplicates", fmt.Sprintf("orijinal_evrak_%02d.txt", i)), []byte(body))
		if err != nil {
			return nil, err
		}
		p2, err := writeDoc(filepath.Join("duplicates", "yedek", fmt.Sprintf("farkli_isimli_kopya_%02d.txt", i)), []byte(body))
		if err != nil {
			return nil, err
		}
		m.ExactDupPairs = append(m.ExactDupPairs, [2]string{p1, p2})
	}

	// Turkish & emoji filenames
	trEmojiFiles := []struct {
		name string
		body string
	}{
		{"Kira_Sözleşmesi_2026_🏠_Çğıöşü.txt", "2026-04-01 Konut kira mukavelesi, iki aylık teminat ve aidat koşulları."},
		{"Fatura_📄_Ödeme_Makbuzu_Şubat.txt", "2026-02-18 Elektrik dağıtım kurumu elektrik tüketim faturası 1.840 TL."},
		{"Toplantı_Notları_🚀_Özeti.md", "# 2026-06-10 Ürün yol haritası toplantısı\nMobil uygulama çıkış tarihi ve bütçe."},
		{"İzin_Formu_🌴_Çalışan.txt", "2026-07-05 Yıllık ücretli izin talep dilekçesi, insan kaynakları onayı."},
	}
	for _, tf := range trEmojiFiles {
		if _, err := writeDoc(filepath.Join("turkce-emoji", tf.name), []byte(tf.body)); err != nil {
			return nil, err
		}
	}

	// Paths longer than 260 characters (created via \\?\ extended-length path on Windows)
	deepRel := filepath.Join(
		"uzun-yol-testi",
		"cok_uzun_klasor_adi_birinci_seviye_arsiv_2026",
		"cok_uzun_klasor_adi_ikinci_seviye_finans_departmani",
		"cok_uzun_klasor_adi_ucuncu_seviye_denetim_kayitlari",
		"cok_uzun_klasor_adi_dorduncu_seviye_yedekler",
	)
	for i := 1; i <= 2; i++ {
		rel := filepath.Join(deepRel, fmt.Sprintf("uzun_yol_belgesi_260_karakterden_fazla_icerik_%02d.txt", i))
		p, err := writeDoc(rel, []byte(fmt.Sprintf("2026-08-15 Uzun yol testi belgesi #%d. 260 karakter siniri asildiginda okunabilirlik kontrolu.", i)))
		if err != nil {
			return nil, err
		}
		m.LongPathFiles = append(m.LongPathFiles, p)
	}

	// Files reserved to be held exclusively locked by helper process during indexing
	for i := 1; i <= 3; i++ {
		p, err := writeDoc(filepath.Join("locked", fmt.Sprintf("kilitli_dosya_%02d.txt", i)), []byte(fmt.Sprintf("Kilitli dosya icerigi #%d", i)))
		if err != nil {
			return nil, err
		}
		m.LockedFilePaths = append(m.LockedFilePaths, p)
	}

	// 2. Fake project WITH .git and package.json (MUST NEVER be modified or renamed!)
	fakeProjFiles := map[string]string{
		filepath.Join("fake-project", ".git", "HEAD"):                     "ref: refs/heads/main\n",
		filepath.Join("fake-project", ".git", "config"):                   "[core]\n\trepositoryformatversion = 0\n",
		filepath.Join("fake-project", "package.json"):                     `{"name":"fake-project","version":"1.0.0"}`,
		filepath.Join("fake-project", "README.md"):                        "# Fake Project\nDo not rename or modify.",
		filepath.Join("fake-project", "src", "main.go"):                   "package main\nfunc main() {}\n",
		filepath.Join("fake-project", "node_modules", "pkg", "index.js"):  "module.exports = {};\n",
		filepath.Join("fake-project", "docs", "architecture_notes.txt"):   "2026-03-10 System design notes inside git repo.",
	}
	for rel, content := range fakeProjFiles {
		if _, err := writeDoc(rel, []byte(content)); err != nil {
			return nil, err
		}
	}

	// 3. Plain code folder WITHOUT .git or package.json (contains code + .txt + .png assets used by code!)
	// Explicitly tests whether auto-rename touches .txt / .png assets in a plain code folder.
	plainCodeFiles := map[string][]byte{
		filepath.Join("plain-code-app", "main.py"):              []byte("with open('assets/labels.txt') as f: print(f.read())\n"),
		filepath.Join("plain-code-app", "utils.go"):             []byte("package plainapp\nconst Version = \"1.0\"\n"),
		filepath.Join("plain-code-app", "assets", "labels.txt"): []byte("2026-01-10 Uygulama etiket listesi: fatura, makbuz, siparis, iade.\n"),
		filepath.Join("plain-code-app", "assets", "prompt.txt"): []byte("2026-01-12 Sistem prompt sablonu: Kullaniciya kisa yanit ver.\n"),
		filepath.Join("plain-code-app", "assets", "sprite.png"): makeSolidLogoPNG(128, 128, color.RGBA{R: 20, G: 200, B: 120, A: 255}),
	}
	for rel, content := range plainCodeFiles {
		if _, err := writeDoc(rel, content); err != nil {
			return nil, err
		}
	}

	// 4. 30 Turkish ground-truth documents + similar decoy/distractor documents
	gtDocs, decoys, queries := buildTurkishSearchBenchmark()
	for _, d := range gtDocs {
		if _, err := writeDoc(filepath.Join("belgeler", d.filename), []byte(d.content)); err != nil {
			return nil, err
		}
	}
	for _, d := range decoys {
		if _, err := writeDoc(filepath.Join("belgeler", "yaniltici", d.filename), []byte(d.content)); err != nil {
			return nil, err
		}
	}
	m.SearchQueries = queries

	// 5. Huge 500 MB log file ONLY in --full mode (streamed in 1 MB chunks, zero RAM spike)
	if mode == ModeFull {
		logPath := filepath.Join(sb.CorpusDir, edgeDir, "massive_500mb.log")
		if err := writeStreamedLogFile(logPath, 500*1024*1024); err != nil {
			return nil, err
		}
		m.HugeLogPath = logPath
		m.TotalFiles++
	}

	// 6. Bulk filler documents to hit ~300 files (--small) or 10,000+ files (--full)
	targetTotal := 300
	if mode == ModeFull {
		targetTotal = 10050
	}

	topics := []string{
		"depo envanter sayim listesi ve raf yerlesim plani",
		"haftalik ekip senkronizasyon gundemi ve gorev dagilimi",
		"sunucu yedekleme politikasi ve felaket kurtarma adimlari",
		"tedarikci teklif degerlendirme matrisi ve teslimat takvimi",
		"musteri destek talep kayitlari ve cozum sureleri",
		"ofis demirbas listesi ve bakim periyotlari",
	}

	fillerIdx := 0
	for m.TotalFiles < targetTotal {
		fillerIdx++
		sub := fmt.Sprintf("arsiv_%02d", fillerIdx%20)
		topic := topics[rng.IntN(len(topics))]
		day := 1 + rng.IntN(28)
		month := 1 + rng.IntN(12)
		body := fmt.Sprintf("2025-%02d-%02d Kayit No %05d: %s. Not: Standart operasyonel belge (%d).",
			month, day, fillerIdx, topic, rng.IntN(99999))
		rel := filepath.Join("arsiv", sub, fmt.Sprintf("kayit_%05d.txt", fillerIdx))
		if _, err := writeDoc(rel, []byte(body)); err != nil {
			return nil, err
		}
	}

	return m, nil
}

func makeSolidLogoPNG(w, h int, c color.RGBA) []byte {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			if (x-w/2)*(x-w/2)+(y-h/2)*(y-h/2) < (w/3)*(w/3) {
				img.SetRGBA(x, y, c)
			} else {
				img.SetRGBA(x, y, color.RGBA{R: 245, G: 245, B: 245, A: 255})
			}
		}
	}
	var buf bytes.Buffer
	_ = png.Encode(&buf, img)
	return buf.Bytes()
}

func writeStreamedLogFile(path string, totalBytes int64) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()

	line := []byte("2026-12-22T10:15:00Z INFO worker=3 processed_batch=128 latency_ms=14 status=ok\n")
	chunk := bytes.Repeat(line, (1024*1024)/len(line)+1)[:1024*1024]

	var written int64
	for written < totalBytes {
		rem := totalBytes - written
		toWrite := chunk
		if rem < int64(len(chunk)) {
			toWrite = chunk[:rem]
		}
		n, err := f.Write(toWrite)
		if err != nil {
			return err
		}
		written += int64(n)
	}
	return nil
}

type benchDoc struct {
	filename string
	content  string
}

// buildTurkishSearchBenchmark returns 30 ground-truth Turkish docs, 20 similar decoy docs,
// and 30 paraphrased Turkish queries that avoid verbatim word-for-word copying.
func buildTurkishSearchBenchmark() ([]benchDoc, []benchDoc, []SearchQueryCase) {
	type triple struct {
		file     string
		category string
		content  string
		query    string // paraphrased / synonym-rich Turkish query
	}

	items := []triple{
		{"doc_01.txt", "Sözleşmeler", "2026-03-01 Kadıköy Moda mahallesindeki 3+1 daire için mal sahibi ile iki aylık teminat bedeli ve yıllık TÜFE artışı üzerinden konut mukavelesi imzalandı.", "ev kiralarken verilen guvence parasi ve enflasyon zammi"},
		{"doc_02.txt", "Faturalar", "2026-04-12 Bulut sunucu kiralama ve alan adı yenileme hizmeti karşılığı KDV dahil 18.400 TL e-belge düzenlendi. Vergi no: 3216549870.", "hosting ve domain yenileme odeme makbuzu"},
		{"doc_03.txt", "Raporlar", "2026-05-20 Üçüncü çeyrek mağaza ciroları geçen yıla göre yüzde 22 yükselirken iade oranları geriledi. Bölge müdürlükleri performans özeti.", "uc aylik satis artisi ve iade analizi"},
		{"doc_04.txt", "İK", "2026-02-14 Yazılım mimarı adayı Ahmet Yılmaz: 9 yıl Golang, PostgreSQL, mikroservis ve yüksek trafikli ödeme sistemleri tecrübesi.", "deneyimli backend gelistirici ozgecmisi"},
		{"doc_05.txt", "Finans", "2026-06-01 Ticari vadesiz hesaptan tedarikçiye yapılan 95.000 TL havale ve EFT hareketlerinin aylık banka hesap dökümü.", "ticari hesap para transferi ekstresi"},
		{"doc_06.txt", "Hukuk", "2026-01-25 İki şirket arasında paylaşılan kaynak kodları ve ticari sırların üçüncü şahıslara ifşa edilmesini yasaklayan gizlilik taahhütnamesi.", "ticari sirlarin korunmasi NDA anlasmasi"},
		{"doc_07.txt", "Sigorta", "2026-07-08 34 ABC 123 plakalı binek otomobilin çarpma, hırsızlık ve doğal afet teminatlarını kapsayan yıllık kasko poliçesi.", "araba kaza ve hirsizlik sigortasi belgesi"},
		{"doc_08.txt", "Sağlık", "2026-08-19 Kardiyoloji polikliniği efor testi, EKG sonucu ve doktorun yazdığı tansiyon ilacı kullanım çizelgesi.", "kalp muayenesi ve tansiyon recetesi"},
		{"doc_09.txt", "Seyahat", "2026-09-03 İstanbul Havalimanı - Münih gidiş dönüş uçuş rezervasyonu, PNR kodu TK9482 ve 23 kg bagaj hakkı.", "almanya ucak bileti ve bagaj bilgisi"},
		{"doc_10.txt", "Eğitim", "2026-06-15 Bilgisayar Mühendisliği lisans mezuniyet belgesi, 3.64 genel not ortalaması ve yüksek onur derecesi.", "universite diploma ve not ortalamasi"},
		{"doc_11.txt", "Vergi", "2026-04-26 KDV beyannamesi tahakkuk fişi, damga vergisi tutarı ve son ödeme tarihi bildirimi.", "devlete odenecek katma deger vergisi tahakkuku"},
		{"doc_12.txt", "İK", "2026-05-01 Çalışanın brüt maaşı, SGK işçi primi, gelir vergisi kesintisi ve net ele geçen ücretini gösteren Nisan ayı ücret pusulası.", "nisan maas bordrosu ve sgk kesintileri"},
		{"doc_13.txt", "Emlak", "2026-03-18 Beşiktaş ilçesi 412 ada 8 parseldeki bağımsız bölümün kat mülkiyeti tapu senedi kaydı.", "dairenin resmi mulkiyet tapu belgesi"},
		{"doc_14.txt", "Teknik", "2026-07-22 Üretim ortamında yaşanan veritabanı kilitlenmesi olayının kök neden analizi, zaman çizelgesi ve kalıcı çözüm aksiyonları.", "canli sistem kesintisi postmortem incelemesi"},
		{"doc_15.txt", "Satın Alma", "2026-08-05 Ofis için 15 adet ergonomik çalışma koltuğu ve 27 inç monitör tedarikine ilişkin firma fiyat teklifi.", "buro sandalyesi ve ekran alim teklifi"},
		{"doc_16.txt", "Lojistik", "2026-09-14 İzmir limanından Rotterdam'a gönderilen 40'lık konteynerin konşimento, gümrük beyannamesi ve çeki listesi.", "deniz yolu ihracat gumruk ve konteyner evraki"},
		{"doc_17.txt", "Pazarlama", "2026-10-02 Sosyal medya reklam bütçesi dağılımı, tıklama başına maliyet ve yeni kullanıcı kazanım hunisi sunumu.", "dijital reklam harcamasi ve musteri donusum orani"},
		{"doc_18.txt", "Hukuk", "2026-02-09 Noter huzurunda düzenlenen, şirket adına banka işlemleri ve resmi daire başvurularını kapsayan genel vekaletname.", "noterden verilen resmi temsil yetkisi"},
		{"doc_19.txt", "Enerji", "2026-11-11 Kış dönemi doğalgaz sayaç okuma endeksi, metreküp tüketimi ve son ödeme tarihli fatura.", "isinma gaz tuketimi aylik faturasi"},
		{"doc_20.txt", "Güvenlik", "2026-05-29 Web uygulaması sızma testi (pentest) bulguları, SQL enjeksiyonu riski ve acil yama önerileri.", "siber guvenlik aciklik ve penetrasyon raporu"},
		{"doc_21.txt", "İK", "2026-07-14 10 Ağustos ile 21 Ağustos tarihleri arasında kullanılacak 10 iş günlük yıllık dinlenme izni onay formu.", "agustos tatil ve yillik izin dilekcesi"},
		{"doc_22.txt", "Finans", "2026-01-31 2025 mali yılı kapanış bilançosu, aktif-pasif dengesi, dönem net karı ve özsermaye tablosu.", "yillik sirket kar zarar ve bilanco tablosu"},
		{"doc_23.txt", "Proje", "2026-04-04 Yeni mobil bankacılık uygulamasının fazları, sprint tarihleri, risk matrisi ve kilometre taşları.", "mobil uygulama gelistirme takvimi ve yol haritasi"},
		{"doc_24.txt", "Müşteri", "2026-08-27 Kurumsal müşterinin garanti süresi içindeki arızalı barkod okuyucu değişim ve servis kayıt formu.", "bozuk cihaz garanti degisim ve teknik servis"},
		{"doc_25.txt", "Yönetim", "2026-09-30 Yönetim kurulu olağan toplantı tutanağı, sermaye artırımı kararı ve imza sirküleri eki.", "sirket ortaklari yonetim karari ve sermaye artisi"},
		{"doc_26.txt", "Araştırma", "2026-10-18 Yerel embedding modellerinin Türkçe belgelerde bellek tüketimi ve arama gecikmesi kıyaslama çalışması.", "turkce metinlerde yapay zeka arama hizi arastirmasi"},
		{"doc_27.txt", "Bakım", "2026-11-03 Apartman asansörünün yıllık periyodik fenni muayenesi ve yeşil etiket uygunluk raporu.", "bina asansor guvenlik kontrol belgesi"},
		{"doc_28.txt", "Otomotiv", "2026-06-28 60.000 km periyodik araç bakımı: motor yağı, polen filtresi ve fren balatası değişim servis faturası.", "arac yag degisimi ve fren balatasi servis ucreti"},
		{"doc_29.txt", "Banka", "2026-03-25 120 ay vadeli konut kredisi ödeme planı, aylık taksit tablosu ve toplam faiz maliyeti.", "ev kredisi aylik taksit ve faiz dokumu"},
		{"doc_30.txt", "İnternet", "2026-12-01 1000 Mbps fiber internet abonelik taahhüdü, modem kira bedeli ve cayma koşulları.", "yuksek hizli fiber modem abonelik sartlari"},
	}

	// Similar decoy/distractor documents to test real precision!
	decoys := []benchDoc{
		{"decoy_01.txt", "2026-03-05 Günlük araç kiralama teslim tutanağı, yakıt seviyesi ve kilometre başlangıç kaydı."},
		{"decoy_02.txt", "2026-04-14 Ofis kırtasiye ve toner alımı için düzenlenen perakende satış fişi 650 TL."},
		{"decoy_03.txt", "2026-05-22 Geçen yılın ilk çeyrek depo stok sayım çizelgesi ve raf düzeni notları."},
		{"decoy_04.txt", "2026-02-19 Grafik tasarımcı iş ilanı: Figma, Illustrator ve kurumsal kimlik tasarımı aranan nitelikler."},
		{"decoy_05.txt", "2026-06-03 Bireysel kredi kartı puan kampanyası ve taksitli alışveriş bilgilendirme broşürü."},
		{"decoy_06.txt", "2026-01-28 Yazılım lisans kullanım kılavuzu ve açık kaynak MIT lisans metni."},
		{"decoy_07.txt", "2026-07-10 Konut deprem sigortası (DASK) yenileme hatırlatma mesajı."},
		{"decoy_08.txt", "2026-08-21 Diş hekimliği kontrol randevusu ve dolgu işlem bilgilendirmesi."},
		{"decoy_09.txt", "2026-09-05 Ankara - İstanbul yüksek hızlı tren bileti ve vagon koltuk numarası."},
		{"decoy_10.txt", "2026-06-18 İngilizce dil kursu katılım sertifikası ve B2 seviye sınav sonucu."},
		{"decoy_11.txt", "2026-04-28 Belediye emlak vergisi taksit tarihleri genel duyurusu."},
		{"decoy_12.txt", "2026-05-04 Stajyer öğrenci haftalık devam çizelgesi ve yemek kartı yükleme listesi."},
		{"decoy_13.txt", "2026-03-20 Yeni açılacak şube için kiralık dükkan ilanları karşılaştırma listesi."},
		{"decoy_14.txt", "2026-07-25 Veritabanı yedekleme betiği kurulum adımları ve cron ayarları."},
		{"decoy_15.txt", "2026-08-08 Kahve makinesi ve mutfak sarf malzemesi sipariş listesi."},
		{"decoy_16.txt", "2026-09-16 Şehir içi kurye gönderi takip numarası ve teslimat imzası."},
		{"decoy_17.txt", "2026-10-05 Fuar stand tasarımı ölçüleri ve broşür baskı adetleri."},
		{"decoy_18.txt", "2026-02-11 Avukatlık bürosu iletişim bilgileri ve danışmanlık ücret tarifesi."},
		{"decoy_19.txt", "2026-11-12 Su sayacı bakım duyurusu ve apartman hidrofor arıza kaydı."},
		{"decoy_20.txt", "2026-05-30 Ofis giriş kartı güvenlik prosedürü ve ziyaretçi kayıt defteri kuralları."},
	}

	gtDocs := make([]benchDoc, 0, len(items))
	queries := make([]SearchQueryCase, 0, len(items))
	for i, it := range items {
		gtDocs = append(gtDocs, benchDoc{filename: it.file, content: it.content})
		queries = append(queries, SearchQueryCase{
			ID:           i + 1,
			Query:        it.query,
			ExpectedFile: it.file,
			Category:     it.category,
		})
	}
	return gtDocs, decoys, queries
}

// NormalizeRelPath returns a lowercase slash-normalized relative path for deterministic snapshot diffs.
func NormalizeRelPath(root, full string) string {
	cleanFull := strings.TrimPrefix(full, `\\?\`)
	rel, err := filepath.Rel(root, cleanFull)
	if err != nil {
		return strings.ToLower(filepath.ToSlash(cleanFull))
	}
	return strings.ToLower(filepath.ToSlash(rel))
}
