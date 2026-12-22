export type Lang = 'tr' | 'en';

const STORAGE_KEY = 'sfos_ui_lang';

export function loadSavedLang(): Lang {
	if (typeof window === 'undefined') return 'tr';
	const v = localStorage.getItem(STORAGE_KEY);
	if (v === 'en' || v === 'tr') return v;
	return 'tr';
}

export function saveLang(lang: Lang): void {
	if (typeof window !== 'undefined') {
		localStorage.setItem(STORAGE_KEY, lang);
	}
}

const dict = {
	tr: {
		// Sidebar
		nav_search: 'Arama',
		nav_collections: 'Koleksiyonlar',
		nav_duplicates: 'Kopya dosyalar',
		nav_rename: 'Adlandırma geçmişi',
		nav_settings: 'Ayarlar',

		// Search
		search_placeholder: 'Dosya içeriğinde ara...',
		searching: 'Aranıyor...',
		results_count: '{n} sonuç',
		filter_all: 'Tümü',
		selected_files_count: '{n} dosya seçildi',
		compare: 'Karşılaştır',
		clear: 'Temizle',
		search_empty_prompt: 'Dosya adı veya içeriğinden bir kelime yazarak arayın.',
		search_no_results: 'Sonuç bulunamadı.',
		page_short: 's. {n}',
		page_full: 'Sayfa {n}',
		close_preview: 'Önizlemeyi kapat',
		open_file: 'Dosyayı Aç',
		reveal_in_folder: 'Klasörde Göster',
		rename: 'Yeniden Adlandır',
		summarize: 'Özetle',
		rename_preview: 'Yeniden adlandırma önizlemesi',
		suggest_with_ai: 'Yapay zeka ile öner',
		confirm_and_apply: 'Onayla ve Uygula',
		cancel: 'İptal',

		// Collections
		collections_title: 'Koleksiyonlar',
		new_btn: '+ Yeni',
		col_name_placeholder: 'Koleksiyon adı',
		col_query_placeholder: 'İlgili kelimeler (ör. beyanname, SGK, vergi)',
		creating: 'Oluşturuluyor...',
		create: 'Oluştur',
		right_click_to_remove: 'Kaldırmak için sağ tıklayın',
		col_empty: 'Bu koleksiyonda henüz dosya yok.',
		open_short: 'Aç',
		folder_short: 'Klasör',
		remove_col_menu: '"{name}" koleksiyonunu kaldır',

		// Duplicates
		duplicates_title: 'Kopya dosyalar',
		duplicates_desc: 'Silmek istediklerinizi işaretleyip topluca kaldırabilirsiniz.',
		deleting: 'Siliniyor...',
		delete_selected: 'Seçilenleri Sil ({n})',
		duplicates_empty: 'Kopya dosya bulunmuyor.',
		exact_copy: 'Birebir kopya',
		very_similar: 'Çok benzer (%{pct})',
		dismiss: 'Yoksay',
		delete: 'Sil',

		// Rename History
		rename_history_title: 'Adlandırma geçmişi',
		rename_history_desc: 'Yapılan adlandırmaları tek tıkla geri alabilirsiniz.',
		reverting: 'Geri alınıyor...',
		revert_all_auto: 'Tüm otomatik adlandırmaları geri al ({n})',
		rename_history_empty: 'Henüz yeniden adlandırılan dosya yok.',
		revert: 'Geri al',
		reverted_tag: 'Geri alındı',
		src_auto: 'Otomatik',
		src_heuristic: 'Öneri',
		src_ai: 'Yapay zeka',

		// Settings
		settings_title: 'Ayarlar',
		indexed_files_stat: '{n} dosya indekslendi',
		privacy_note: 'Dosyalarınız ve arama veritabanınız yalnızca bu bilgisayarda saklanır; harici sunucuya gönderilmez.',
		language_label: 'Arayüz dili',
		language_desc: 'Uygulama metinleri ve isteğe bağlı özetleme/karşılaştırma dili.',
		watched_folders_heading: 'İzlenen klasörler',
		folder_path_placeholder: 'Klasör yolu (ör. C:\\Users\\kadir\\Documents)',
		browse: 'Gözat',
		add: 'Ekle',
		network_share: 'Ağ paylaşımı',
		local_folder: 'Yerel klasör',
		auto_rename_checkbox: 'Otomatik adlandırma',
		remove: 'Kaldır',
		auto_rename_title: 'İzlenen klasörlerde otomatik yeniden adlandırma',
		auto_rename_desc:
			'Yalnızca yukarıda işaretlediğiniz klasörlerdeki belgeler tarih ve kategoriye göre adlandırılır. Kod/proje ve sistem dosyalarına dokunulmaz; işlemler Adlandırma geçmişinden geri alınabilir.',
		llm_title: 'Özetleme ve karşılaştırma modeli',
		llm_desc: 'İsteğe bağlıdır; yalnızca Özetle veya Karşılaştır dediğinizde kullanılır.',
		llm_off: 'Kapalı',
		llm_ollama: 'Ollama (Yerel)',
		llm_openai: 'OpenAI-uyumlu API',
		server_url: 'Sunucu adresi',
		model: 'Model',
		refreshing: 'Yenileniyor...',
		list_models: 'Modelleri listele',
		base_url: 'Base URL',
		api_key: 'API Anahtarı',
		saving: 'Kaydediliyor...',
		save: 'Kaydet',

		// Modal & Banners & Status
		first_run_setup: 'İlk kurulum hazırlanıyor: {item}',
		loading_models: 'Modeller yükleniyor...',
		preparing: 'Hazırlanıyor...',
		summarizing: 'Özetleniyor...',
		error_label: 'Hata',
		close: 'Kapat',
		status_starting: 'Başlatılıyor...',
		status_ready: 'Hazır',
		status_downloading: 'İndiriliyor: {item} (%{pct})',
		status_indexed: 'İndekslendi: {name}',
		status_updated: 'Güncellendi: {name}',
		status_dup_found: 'Kopya dosya tespit edildi',
		status_scan_done: 'Tarama tamamlandı ({n} yeni)',
		status_auto_renamed: '{n} dosya yeniden adlandırıldı',
		status_rename_applied: 'Dosya yeniden adlandırıldı',
		status_rename_reverted: 'Adlandırma geri alındı',
		status_conn_err: 'Bağlantı hatası: {msg}',
		files_count_footer: '{n} dosya',
		pick_folder_title: 'İzlenecek Klasörü Seçin',

		// Toasts & Confirms
		toast_search_err: 'Arama hatası: {msg}',
		toast_max_compare: 'En fazla 5 belge karşılaştırılabilir.',
		confirm_bulk_delete: 'Seçili {n} dosya diskten kalıcı olarak silinecek. Emin misiniz?',
		toast_deleted_bulk: '{ok} dosya silindi',
		toast_deleted_bulk_fail: '{ok} dosya silindi, {fail} dosya silinemedi.',
		confirm_delete_file: '"{name}" dosyasını diskten kalıcı olarak silmek istediğinize emin misiniz?',
		toast_file_deleted: '"{name}" silindi.',
		toast_delete_err: 'Silme hatası: {msg}',
		toast_dup_dismissed: 'Çift yoksayıldı.',
		toast_err: 'Hata: {msg}',
		toast_rename_sug_err: 'İsim önerisi alınamadı: {msg}',
		toast_renamed: 'Yeniden adlandırıldı: {name}',
		toast_rename_err: 'Yeniden adlandırma hatası: {msg}',
		toast_reverted: 'Dosya eski adına döndürüldü.',
		toast_revert_err: 'Geri alma hatası: {msg}',
		confirm_revert_all: '{n} otomatik adlandırma geri alınacak. Onaylıyor musunuz?',
		toast_reverted_bulk: '{n} dosya eski adına döndürüldü.',
		toast_revert_bulk_err: 'Toplu geri alma hatası: {msg}',
		toast_col_created: '"{name}" oluşturuldu.',
		toast_col_err: 'Koleksiyon hatası: {msg}',
		confirm_delete_col: '"{name}" koleksiyonunu kaldırmak istediğinize emin misiniz?\n(Diskteki dosyalarınıza dokunulmaz.)',
		toast_col_removed: '"{name}" kaldırıldı.',
		compare_title: '{n} belge karşılaştırması',
		compare_label: 'Karşılaştırma',
		toast_root_added: 'Klasör eklendi: {path}',
		toast_root_add_err: 'Klasör ekleme hatası: {msg}',
		toast_root_removed: 'Klasör kaldırıldı.',
		confirm_auto_rename_global:
			'Otomatik adlandırmayı etkinleştirmek istiyor musunuz?\n\n' +
			'• Yalnızca aşağıda "Otomatik adlandırma" işaretlediğiniz klasörlerdeki belgeler tarih ve kategoriye göre yeniden adlandırılır.\n' +
			'• Kod ve proje klasörlerine (.git, package.json, go.mod, kaynak kod içeren klasörler) kesinlikle dokunulmaz.\n' +
			'• Tüm adlandırmalar Adlandırma geçmişinden tek tıkla geri alınabilir.',
		toast_auto_rename_on: 'Otomatik adlandırma açıldı (yalnızca seçili klasörlerde çalışır).',
		toast_auto_rename_off: 'Otomatik adlandırma kapatıldı.',
		toast_setting_err: 'Ayar güncellenemedi: {msg}',
		confirm_auto_rename_root:
			'"{path}" klasörü için otomatik adlandırmayı açmak istiyor musunuz?\n\nBu klasördeki belgeler (kod/proje klasörleri hariç) otomatik olarak tarih_kategori_baslik biçiminde adlandırılacaktır.',
		toast_root_ar_on: 'Klasör otomatik adlandırmaya eklendi.',
		toast_root_ar_off: 'Klasör otomatik adlandırmadan çıkarıldı.',
		toast_update_err: 'Güncellenemedi: {msg}',
		toast_models_found: '{n} model bulundu.',
		toast_ollama_err: 'Ollama erişilemedi: {msg}',
		toast_saved: 'Ayarlar kaydedildi.',
		toast_save_err: 'Kaydetme hatası: {msg}'
	},
	en: {
		// Sidebar
		nav_search: 'Search',
		nav_collections: 'Collections',
		nav_duplicates: 'Duplicates',
		nav_rename: 'Rename history',
		nav_settings: 'Settings',

		// Search
		search_placeholder: 'Search file contents...',
		searching: 'Searching...',
		results_count: '{n} results',
		filter_all: 'All',
		selected_files_count: '{n} files selected',
		compare: 'Compare',
		clear: 'Clear',
		search_empty_prompt: 'Type a word or phrase to search file names and contents.',
		search_no_results: 'No results found.',
		page_short: 'p. {n}',
		page_full: 'Page {n}',
		close_preview: 'Close preview',
		open_file: 'Open File',
		reveal_in_folder: 'Show in Folder',
		rename: 'Rename',
		summarize: 'Summarize',
		rename_preview: 'Rename preview',
		suggest_with_ai: 'Suggest with AI',
		confirm_and_apply: 'Confirm & Apply',
		cancel: 'Cancel',

		// Collections
		collections_title: 'Collections',
		new_btn: '+ New',
		col_name_placeholder: 'Collection name',
		col_query_placeholder: 'Related keywords (e.g. invoice, tax, receipt)',
		creating: 'Creating...',
		create: 'Create',
		right_click_to_remove: 'Right-click to remove',
		col_empty: 'No files in this collection yet.',
		open_short: 'Open',
		folder_short: 'Folder',
		remove_col_menu: 'Remove "{name}"',

		// Duplicates
		duplicates_title: 'Duplicate files',
		duplicates_desc: 'Select the files you want to delete and remove them in bulk.',
		deleting: 'Deleting...',
		delete_selected: 'Delete Selected ({n})',
		duplicates_empty: 'No duplicate files found.',
		exact_copy: 'Exact copy',
		very_similar: 'Very similar ({pct}%)',
		dismiss: 'Dismiss',
		delete: 'Delete',

		// Rename History
		rename_history_title: 'Rename history',
		rename_history_desc: 'Revert any rename back to its original filename with one click.',
		reverting: 'Reverting...',
		revert_all_auto: 'Revert all automatic renames ({n})',
		rename_history_empty: 'No renamed files yet.',
		revert: 'Revert',
		reverted_tag: 'Reverted',
		src_auto: 'Automatic',
		src_heuristic: 'Suggestion',
		src_ai: 'AI',

		// Settings
		settings_title: 'Settings',
		indexed_files_stat: '{n} files indexed',
		privacy_note: 'Your files and search index stay strictly on this computer; nothing is sent to external servers.',
		language_label: 'Interface language',
		language_desc: 'App interface and optional AI summary/comparison language.',
		watched_folders_heading: 'Watched folders',
		folder_path_placeholder: 'Folder path (e.g. C:\\Users\\name\\Documents)',
		browse: 'Browse',
		add: 'Add',
		network_share: 'Network share',
		local_folder: 'Local folder',
		auto_rename_checkbox: 'Auto-rename',
		remove: 'Remove',
		auto_rename_title: 'Automatic renaming in watched folders',
		auto_rename_desc:
			'Only documents inside folders explicitly checked above are renamed by date and category. Code/project and system folders are never touched; all changes can be reverted from Rename history.',
		llm_title: 'Summarization & comparison model',
		llm_desc: 'Optional; used only when you click Summarize or Compare.',
		llm_off: 'Off',
		llm_ollama: 'Ollama (Local)',
		llm_openai: 'OpenAI-compatible API',
		server_url: 'Server URL',
		model: 'Model',
		refreshing: 'Refreshing...',
		list_models: 'List models',
		base_url: 'Base URL',
		api_key: 'API Key',
		saving: 'Saving...',
		save: 'Save',

		// Modal & Banners & Status
		first_run_setup: 'First-time setup: {item}',
		loading_models: 'Loading models...',
		preparing: 'Preparing...',
		summarizing: 'Summarizing...',
		error_label: 'Error',
		close: 'Close',
		status_starting: 'Starting...',
		status_ready: 'Ready',
		status_downloading: 'Downloading: {item} ({pct}%)',
		status_indexed: 'Indexed: {name}',
		status_updated: 'Updated: {name}',
		status_dup_found: 'Duplicate file detected',
		status_scan_done: 'Scan complete ({n} new)',
		status_auto_renamed: '{n} files renamed',
		status_rename_applied: 'File renamed',
		status_rename_reverted: 'Rename reverted',
		status_conn_err: 'Connection error: {msg}',
		files_count_footer: '{n} files',
		pick_folder_title: 'Select Folder to Watch',

		// Toasts & Confirms
		toast_search_err: 'Search error: {msg}',
		toast_max_compare: 'You can compare up to 5 documents at once.',
		confirm_bulk_delete: 'Permanently delete {n} selected files from disk? Are you sure?',
		toast_deleted_bulk: '{ok} files deleted',
		toast_deleted_bulk_fail: '{ok} files deleted, {fail} failed.',
		confirm_delete_file: 'Permanently delete "{name}" from disk?',
		toast_file_deleted: '"{name}" deleted.',
		toast_delete_err: 'Delete error: {msg}',
		toast_dup_dismissed: 'Pair dismissed.',
		toast_err: 'Error: {msg}',
		toast_rename_sug_err: 'Could not get rename suggestion: {msg}',
		toast_renamed: 'Renamed: {name}',
		toast_rename_err: 'Rename error: {msg}',
		toast_reverted: 'File restored to its original name.',
		toast_revert_err: 'Revert error: {msg}',
		confirm_revert_all: 'Revert {n} automatic renames? Continue?',
		toast_reverted_bulk: '{n} files restored to their original names.',
		toast_revert_bulk_err: 'Bulk revert error: {msg}',
		toast_col_created: '"{name}" created.',
		toast_col_err: 'Collection error: {msg}',
		confirm_delete_col: 'Remove collection "{name}"?\n(Your files on disk will not be touched.)',
		toast_col_removed: '"{name}" removed.',
		compare_title: 'Comparing {n} documents',
		compare_label: 'Comparison',
		toast_root_added: 'Folder added: {path}',
		toast_root_add_err: 'Could not add folder: {msg}',
		toast_root_removed: 'Folder removed.',
		confirm_auto_rename_global:
			'Enable automatic renaming?\n\n' +
			'• Only documents in folders where you check "Auto-rename" below will be renamed by date and category.\n' +
			'• Code and project folders (.git, package.json, go.mod, or any folder containing source code) are never touched.\n' +
			'• Every rename can be reverted with one click from Rename history.',
		toast_auto_rename_on: 'Automatic renaming enabled (only for selected folders).',
		toast_auto_rename_off: 'Automatic renaming disabled.',
		toast_setting_err: 'Could not update setting: {msg}',
		confirm_auto_rename_root:
			'Enable automatic renaming for "{path}"?\n\nDocuments in this folder (excluding code/project trees) will be automatically renamed as date_category_title.',
		toast_root_ar_on: 'Folder added to auto-rename.',
		toast_root_ar_off: 'Folder removed from auto-rename.',
		toast_update_err: 'Could not update: {msg}',
		toast_models_found: '{n} models found.',
		toast_ollama_err: 'Could not reach Ollama: {msg}',
		toast_saved: 'Settings saved.',
		toast_save_err: 'Save error: {msg}'
	}
} as const;

export type I18nKey = keyof (typeof dict)['tr'];

export function translate(lang: Lang, key: I18nKey, vars?: Record<string, string | number>): string {
	let text: string = dict[lang]?.[key] ?? dict.tr[key] ?? key;
	if (vars) {
		for (const [k, v] of Object.entries(vars)) {
			text = text.replaceAll(`{${k}}`, String(v));
		}
	}
	return text;
}
