# Semantic File OS

**Türkçe** | [English](README.en.md)

Windows öncelikli, sıfır Python bağımlılıklı, yerel-öncelikli (local-first) dosya ve belge arama motoru.

Belgelerinizi buluta göndermeden ve diskteki klasör düzeninizi bozmadan arka planda indeksler; metin, PDF, Office belgeleri ve görseller içinde doğal dille arama, sanal koleksiyonlar, kopya tespiti ve isteğe bağlı geri alınabilir yeniden adlandırma sunar.

---

## Temel Özellikler

- **Sıfır Python / Sıfır CGO (`CGO_ENABLED=0`) Go Çekirdeği:** Tek ikili dosya (`sfos-daemon.exe` / `sfos-cli.exe`) ile düşük bellek tüketimi.
- **Hibrit Arama Motoru:** SQLite üzerinde `FTS5` (Türkçe diakritik toleranslı BM25) ve `sqlite-vec` (384 boyutlu kosinüs benzerliği) sonuçlarını Reciprocal Rank Fusion (RRF, $k=60$) ile birleştirir.
- **Gömülü ONNX Yapay Zeka (`pure-onnx/ort`):**
  - Çok dilli embedding: `multilingual-e5-small` (INT8 quantized, `"passage: "` / `"query: "` asimetrik ön ekleri, mean pooling + L2 normalizasyonu).
  - Gömülü OCR: PP-OCRv4/v5 Latin (Türkçe destekli) — `.png`, `.jpg`, `.jpeg`, `.webp` görselleri ve metin katmanı olmayan PDF sayfaları (`< 20` karakter) için; görseller RAM koruması için en fazla `1600px` ölçeklenir.
  - Yazısız görsel filtresi: OCR çıktısı `< 15` karakter olan logolar/ikonlar vektör indeksine alınmaz, yalnızca dosya adıyla kelime aramasında kalır.
- **Sanal Koleksiyonlar:** Diskteki dosya yollarını değiştirmeden içerik benzerliğine göre dinamik sanal klasörler (varsayılan 8 kategori + kullanıcı tanımlı koleksiyonlar).
- **Kopya Dosya Tespiti:** Kesin (`BLAKE3` %100) ve anlamsal (`vec_files` kosinüs $\ge 0.95$) kopya çiftlerini tespit eder; arayüzden tekli veya seçerek toplu silme / yoksayma sunar.
- **Güvenli Yeniden Adlandırma & Geri Alma:**
  - Elle adlandırmada canlı `eski_ad → yeni_ad` önizlemesi.
  - Otomatik adlandırma **varsayılan olarak kapalıdır**; yalnızca kullanıcının ayrıca seçtiği klasörlerde çalışır. Üst dizinlerde `.git`, `package.json`, `go.mod`, `Cargo.toml`, `pyproject.toml` veya kaynak kod dosyaları bulunan tüm klasör ve alt klasörler hariç tutulur.
  - Tüm adlandırmalar `rename_history` tablosuna kaydedilir ve tek tek ya da topluca geri alınabilir.
- **Windows OneDrive Koruması:** `FILE_ATTRIBUTE_OFFLINE`, `FILE_ATTRIBUTE_RECALL_ON_OPEN` ve `FILE_ATTRIBUTE_RECALL_ON_DATA_ACCESS` bayraklı bulut dosyaları açılmadan atlanır (istemsiz bulut indirmesi tetiklenmez).
- **Masaüstü Arayüzü (Tauri v2 + SvelteKit + Tailwind CSS):** Sistem tepsisi, `Alt+Space` global kısayolu, `Esc` ile gizleme, `X` ile tepsiye küçültme ve çıkışta sidecar sürecini temiz sonlandırma.
- **İsteğe Bağlı Özetleme / Karşılaştırma (Ollama & BYOK):** Yalnızca kullanıcı istediğinde devreye giren yerel Ollama veya OpenAI-uyumlu API bağdaştırıcısı (2–5 belge karşılaştırma ve tek belge özetleme).

---

## Mimari ve Klasör Yapısı

```text
semantic-file-os/
├── core/                         # Go çekirdeği (CGO_ENABLED=0)
│   ├── cmd/
│   │   ├── sfos-daemon/          # Arka plan izleyici + yerel HTTP/SSE API (Tauri sidecar)
│   │   ├── sfos-cli/             # Komut satırı arayüzü
│   │   └── sfos-chaos-gen/       # Kaos, bütünlük, arama ve yük testi aracı
│   └── internal/
│       ├── ai/onnx/              # pure-onnx/ort embedder, saf Go Unigram tokenizer, PP-OCRv4/v5
│       ├── ai/llm/               # İsteğe bağlı Ollama & OpenAI-uyumlu API bağdaştırıcısı
│       ├── chunker/              # UTF-8 / Türkçe uyumlu örtüşmeli metin parçalayıcı
│       ├── intelligence/         # Sanal koleksiyon sınıflandırma, kopya tespiti, güvenli adlandırma
│       ├── parser/               # Saf Go .pdf, .docx, .xlsx, .txt/.md ve OCR köprüsü
│       ├── pipeline/             # Sınırlı worker pool indeksleyici ve taşınma (BLAKE3) tespiti
│       ├── server/               # X-SFOS-Token korumalı yerel HTTP + SSE API
│       ├── storage/              # SQLite (ncruces/go-sqlite3 WASM) + FTS5 + sqlite-vec + migrations
│       ├── watcher/              # fsnotify + 1000ms debounce + sınırlı kuyruk + OneDrive koruması
│       └── chaos/                # Deterministik üreteç ve 4 test paketi
├── app/                          # Tauri v2 + SvelteKit SPA (@sveltejs/adapter-static) + Tailwind CSS
│   ├── src/                      # Arayüz ve tipli API/SSE istemcisi
│   └── src-tauri/                # Rust sidecar yöneticisi, sistem tepsisi, global kısayol, paketleme
├── models/                       # Model manifesti (ağırlıklar ilk çalıştırmada indirilir)
├── scripts/                      # Windows sidecar ve onnxruntime.dll paketleme betiği
└── .github/workflows/            # Windows üzerinde her push'ta çalışan sfos-chaos-gen --small CI
```

---

## Ölçülen Test Sonuçları (`sfos-chaos-gen`)

Aşağıdaki tüm değerler Windows üzerinde `sfos-chaos-gen --small --seed 42` (300 deterministik dosya: 30 Türkçe referans belge, 20 benzer yanıltıcı belge, bozuk DOCX/XLSX, 0 bayt ve şifreli PDF, yazısız PNG'ler, 260+ karakterli yollar, Türkçe/emojili adlar, kilitli dosyalar, `.git`+`package.json` içeren `fake-project/` ve `.git` içermeyen `plain-code-app/`) ile doğrudan ölçülmüştür.

### 1. Arama Kalitesi (30 Türkçe Parafraz Sorgu — Tüm 300 Dosya İçinde)

Sorgular belgelerdeki kelimeleri aynen tekrarlamaz ve korpusta 20 adet benzer yanıltıcı belge bulunur.

| Motor | Top-1 | Top-5 | Ort. Sorgu Gecikmesi |
|---|---:|---:|---:|
| **FTS5 (BM25)** | 14 / 30 (**%46,7**) | 24 / 30 (**%80,0**) | 5,7 – 8,2 ms |
| **Hibrit RRF (FTS5 + ONNX)** | 20 / 30 (**%66,7**) | 24 / 30 (**%80,0**) | 375,0 ms *(CPU sorgu embedding dahil)* |

- Hibrit arama **Top-1 başarısını %46,7'den %66,7'ye çıkarırken**, **Top-5 her iki motorda da %80,0** ölçülmüştür.
- **Not:** Semantik arama eşiği (`0.845`) bu 30 sorgunun geçmesi için ayarlanmamıştır; eşik üzerinde yapılacak herhangi bir ince ayar ayrı bir doğrulama sorgu kümesiyle test edilmelidir.

### 2. İndeksleme ve Yük Performansı

İndeksleme hızı ONNX embedding'in açık veya kapalı olmasına göre belirgin şekilde değişir:

| Senaryo | Mod | Ölçülen Sonuç |
|---|---|---|
| 300 dosyalık korpus (287/294 geçerli dosya) | **ONNX kapalı** (`-no-embed -no-ocr`) | **4,07 sn** (~70 dosya/sn) |
| 300 dosyalık korpus (287/294 geçerli dosya) | **ONNX açık** (`multilingual-e5-small-int8`, CPU) | **193 – 195 sn** (~1,5 dosya/sn) |
| Daemon yük testi (500 dosya/sn × 10 sn = 5.000 dosya) | **ONNX kapalı** (`-no-embed -no-ocr`) | 60,3 sn boşalma penceresinde **4.176 / 5.000** dosya indekslendi (~69 dosya/sn), En yüksek RAM: **91,7 MB**, Ort. CPU: **%4,0**, Çökme: **0** |

### 3. Bütünlük, Regresyon ve Çökme Kurtarma

- **İndeksleme bütünlüğü:** Önce/sonra BLAKE3 karşılaştırmasında **0** izinsiz değişiklik/silme.
- **260+ karakterli yollar:** **2 / 2** indekslendi.
- **Yazısız görseller:** **0** görsel vektör indeksine (`vec_files`) girdi.
- **Otomatik adlandırma regresyonu:** Kapalıyken **0**, seçilmeyen klasörde **0**, `fake-project/` içinde **0**, `plain-code-app/` içinde **0** dosya adlandırıldı.
- **Zorla kapatma kurtarma:** 25 dosyalık toplu adlandırma ortasında süreç `Kill` ile sonlandırıldığında SQLite sağlam kaldı, **0** kayıp dosya, **0** disk–DB uyumsuzluğu ve tüm dosyalar orijinal adlarına geri döndürüldü.
- **Temizlik / NTFS Junction güvenliği:** Sandbox içindeki junction hedefindeki harici klasöre dokunulmadığı birim testiyle doğrulandı.

---

## Kurulum ve Kullanım

### Windows Kurulum Paketi (Önerilen)
GitHub **Releases** sayfasından en güncel kurulum paketini indirip çalıştırabilirsiniz:
- `Semantic.File.OS_0.4.1_x64-setup.exe` (NSIS)
- `Semantic.File.OS_0.4.1_x64_en-US.msi` (MSI)

İlk çalıştırmada `multilingual-e5-small` (~115 MB) ve PP-OCRv4/v5 (~10 MB) modelleri `%APPDATA%\SemanticFileOS\models` altına otomatik indirilir; ilerleme uygulama içinde canlı gösterilir.

### Kaynaktan Derleme (Windows / PowerShell)

Gereksinimler: **Go 1.23+**, **Node.js 20+**, **Rust (Cargo)** — C derleyicisi / MinGW / Python gerekmez.

```powershell
# 1. Go çekirdeğini, CLI'yi ve Tauri sidecar + onnxruntime.dll paketini derle
powershell -ExecutionPolicy Bypass -File .\scripts\build-sidecar.ps1

# 2. Masaüstü arayüz bağımlılıklarını kur ve Windows kurulum paketlerini oluştur
cd app
npm.cmd install
npx.cmd tauri build
```

### CLI ve Kaos Testi

```powershell
cd core

# Klasör indeksleme ve hibrit arama
.\bin\sfos-cli.exe index -v "C:\Belgeler"
.\bin\sfos-cli.exe search -mode hybrid "kira depozito"
.\bin\sfos-cli.exe collections -files
.\bin\sfos-cli.exe duplicates

# Kaos, bütünlük ve yük testini izole geçici klasörde çalıştır
go build -o bin\sfos-chaos-gen.exe ./cmd/sfos-chaos-gen
.\bin\sfos-chaos-gen.exe --small --seed 42 --load-duration 10s
# ONNX hibrit arama dahil çalıştırmak için:
.\bin\sfos-chaos-gen.exe --small --with-onnx --seed 42 --load-duration 10s
```

---

## Lisans

Bu proje kişisel/yerel kullanım ve geliştirme amacıyla hazırlanmıştır.
