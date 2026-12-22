<script lang="ts">
	import { onMount, onDestroy } from 'svelte';
	import {
		DaemonClient,
		waitForDaemonConfig,
		openFile,
		revealInFolder,
		hideWindow,
		pickFolder,
		onFocusSearch,
		type SearchResult,
		type VirtualCollection,
		type DuplicatePair,
		type RenameSuggestion,
		type RenameHistoryRecord,
		type WatchedRoot,
		type IndexStats,
		type LLMConfig
	} from '$lib/api/client';
	import { loadSavedLang, saveLang, translate, type I18nKey, type Lang } from '$lib/i18n';

	type Tab = 'search' | 'collections' | 'duplicates' | 'rename' | 'settings';

	let lang = $state<Lang>(loadSavedLang());
	function t(key: I18nKey, vars?: Record<string, string | number>): string {
		return translate(lang, key, vars);
	}

	async function setLanguage(next: Lang) {
		lang = next;
		saveLang(next);
		if (daemonStatus === 'connected' && !modelDownload) {
			liveStatusText = t('status_ready');
		}
		if (client) {
			try {
				await client.saveGeneralSettings({ language: next });
			} catch {
				// localStorage already persisted
			}
		}
	}

	let activeTab = $state<Tab>('search');
	let client = $state<DaemonClient | null>(null);
	let daemonStatus = $state<'connecting' | 'connected' | 'error'>('connecting');
	let sseConnected = $state(false);
	let liveStatusText = $state(translate(loadSavedLang(), 'status_starting'));
	let toastMsg = $state<string | null>(null);

	// Search state (Hybrid is always default)
	let searchInputEl = $state<HTMLInputElement | null>(null);
	let query = $state('');
	let selectedCollectionFilter = $state<number>(0);
	let searching = $state(false);
	let results = $state<SearchResult[]>([]);
	let selectedIndex = $state<number>(-1);
	let checkedFileIds = $state<number[]>([]);

	// First-run model download progress state
	let modelDownload = $state<{ item: string; downloaded: number; total: number; percent: number } | null>(null);
	let modelsReady = $state(true);

	// Inline rename state
	let renameSuggestion = $state<RenameSuggestion | null>(null);
	let renameDraft = $state('');
	let renameBusy = $state(false);

	// Pro AI Modal & Settings state
	let aiModal = $state<{ title: string; subtitle: string; markdown: string; loading: boolean; error?: string } | null>(null);
	let llmConfig = $state<LLMConfig>({
		provider: 'none',
		ollama_url: 'http://127.0.0.1:11434',
		ollama_model: 'llama3.2',
		openai_base_url: 'https://api.openai.com/v1',
		openai_api_key: '',
		openai_model: 'gpt-4o-mini'
	});
	let ollamaModels = $state<string[]>([]);
	let llmSaving = $state(false);
	let ollamaLoading = $state(false);

	// Data stores
	let stats = $state<IndexStats | null>(null);
	let collections = $state<VirtualCollection[]>([]);
	let activeCollectionId = $state<number | null>(null);
	let duplicates = $state<DuplicatePair[]>([]);
	let selectedDupFileIds = $state<number[]>([]);
	let dupDeleteBusy = $state(false);
	let renameHistory = $state<RenameHistoryRecord[]>([]);
	let roots = $state<WatchedRoot[]>([]);

	// Context menu for Virtual Collections (right-click delete)
	let colContextMenu = $state<{ x: number; y: number; col: VirtualCollection } | null>(null);

	// Forms
	let showNewColForm = $state(false);
	let newColName = $state('');
	let newColQuery = $state('');
	let newColBusy = $state(false);

	let newRootPath = $state('');
	let newRootBusy = $state(false);
	let autoRenameEnabled = $state(false);
	let autoRenameBusy = $state(false);
	let bulkRevertBusy = $state(false);

	let debounceTimer: ReturnType<typeof setTimeout> | null = null;
	let closeSSE: (() => void) | null = null;
	let unlistenFocus: (() => void) | null = null;

	const selectedResult = $derived(selectedIndex >= 0 ? (results[selectedIndex] ?? null) : null);
	const nonEmptyCollections = $derived(collections.filter((c) => c.file_count > 0));
	const activeCollection = $derived(
		collections.find((c) => c.id === activeCollectionId) ?? collections[0] ?? null
	);
	const activeAutoRenameCount = $derived(
		renameHistory.filter((h) => h.status === 'applied' && h.suggested_by === 'auto_heuristic').length
	);

	function showToast(msg: string) {
		toastMsg = msg;
		setTimeout(() => {
			if (toastMsg === msg) toastMsg = null;
		}, 3500);
	}

	function escapeHtml(s: string): string {
		return s.replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;');
	}

	function formatSnippetHtml(snippet: string): string {
		const safe = escapeHtml(snippet || '');
		return safe.replace(/\[([^\]]+)\]/g, '<mark>$1</mark>');
	}

	function calibrateSimPct(sem: number): number {
		return Math.max(0, Math.min(100, Math.round(((sem - 0.8) / 0.15) * 100)));
	}

	function baseName(fullPath: string): string {
		const normalized = fullPath.replace(/\\/g, '/');
		const idx = normalized.lastIndexOf('/');
		return idx >= 0 ? normalized.slice(idx + 1) : fullPath;
	}

	function dirName(fullPath: string): string {
		const idx = Math.max(fullPath.lastIndexOf('\\'), fullPath.lastIndexOf('/'));
		return idx > 0 ? fullPath.slice(0, idx) : '';
	}

	function middleTruncatePath(fullPath: string, maxLen = 56): string {
		if (!fullPath || fullPath.length <= maxLen) return fullPath;
		const headLen = Math.max(14, Math.floor(maxLen * 0.34));
		const tailLen = maxLen - headLen - 1;
		return `${fullPath.slice(0, headLen)}…${fullPath.slice(fullPath.length - tailLen)}`;
	}

	function formatRenameSource(src: string): string {
		if (src === 'auto_heuristic') return t('src_auto');
		if (src === 'heuristic') return t('src_heuristic');
		return t('src_ai');
	}

	function formatDate(unixSec: number): string {
		if (!unixSec) return '-';
		return new Date(unixSec * 1000).toLocaleString(lang === 'en' ? 'en-US' : 'tr-TR');
	}

	function renderSimpleMarkdown(md: string): string {
		const lines = escapeHtml(md || '').split('\n');
		const out: string[] = [];
		let inList = false;
		for (const raw of lines) {
			const line = raw.trimEnd();
			const bolded = line.replace(/\*\*([^*]+)\*\*/g, '<strong class="text-zinc-100">$1</strong>');
			if (/^###\s+/.test(bolded)) {
				if (inList) { out.push('</ul>'); inList = false; }
				out.push(`<h4 class="mt-3 mb-1 text-sm font-semibold text-zinc-200">${bolded.replace(/^###\s+/, '')}</h4>`);
			} else if (/^##\s+/.test(bolded)) {
				if (inList) { out.push('</ul>'); inList = false; }
				out.push(`<h3 class="mt-4 mb-1.5 text-base font-semibold text-zinc-100">${bolded.replace(/^##\s+/, '')}</h3>`);
			} else if (/^#\s+/.test(bolded)) {
				if (inList) { out.push('</ul>'); inList = false; }
				out.push(`<h2 class="mt-4 mb-2 text-lg font-bold text-white">${bolded.replace(/^#\s+/, '')}</h2>`);
			} else if (/^[-*]\s+/.test(bolded)) {
				if (!inList) { out.push('<ul class="my-1.5 list-disc space-y-1 pl-5">'); inList = true; }
				out.push(`<li>${bolded.replace(/^[-*]\s+/, '')}</li>`);
			} else if (bolded.trim() === '') {
				if (inList) { out.push('</ul>'); inList = false; }
			} else {
				if (inList) { out.push('</ul>'); inList = false; }
				out.push(`<p class="my-1.5">${bolded}</p>`);
			}
		}
		if (inList) out.push('</ul>');
		return out.join('');
	}

	async function refreshAll() {
		if (!client) return;
		try {
			const [s, cols, dups, hist, rts, llmRes, health, genSettings] = await Promise.all([
				client.getStats(),
				client.getCollections(true),
				client.getDuplicates(),
				client.getRenameHistory(),
				client.getRoots(),
				client.getLLMSettings().catch(() => null),
				client.getHealth().catch(() => null),
				client.getGeneralSettings().catch(() => null)
			]);
			stats = s;
			collections = cols;
			if (!activeCollectionId && cols.length > 0) {
				activeCollectionId = cols[0].id;
			}
			duplicates = dups;
			const activeDupIds = new Set<number>();
			for (const d of dups) {
				activeDupIds.add(d.file_id_a);
				activeDupIds.add(d.file_id_b);
			}
			selectedDupFileIds = selectedDupFileIds.filter((id) => activeDupIds.has(id));
			renameHistory = hist;
			roots = rts;
			if (llmRes?.config) {
				llmConfig = llmRes.config;
			}
			if (genSettings) {
				autoRenameEnabled = genSettings.auto_rename_enabled;
				if (genSettings.language === 'en' || genSettings.language === 'tr') {
					lang = genSettings.language;
					saveLang(genSettings.language);
				}
			}
			if (health) {
				modelsReady = health.models_ready;
				if (!health.models_ready && health.models_status) {
					liveStatusText = health.models_status;
				}
			}
		} catch (e) {
			console.error('refreshAll error:', e);
		}
	}

	function scheduleSearch() {
		if (debounceTimer) clearTimeout(debounceTimer);
		if (!query.trim()) {
			results = [];
			selectedIndex = -1;
			renameSuggestion = null;
			return;
		}
		debounceTimer = setTimeout(() => {
			void runSearch();
		}, 200);
	}

	async function runSearch() {
		if (!client || !query.trim()) return;
		searching = true;
		try {
			const res = await client.search(
				query.trim(),
				'hybrid',
				25,
				selectedCollectionFilter > 0 ? selectedCollectionFilter : undefined
			);
			results = res.results || [];
			selectedIndex = -1;
			renameSuggestion = null;
		} catch (e) {
			showToast(t('toast_search_err', { msg: (e as Error).message }));
		} finally {
			searching = false;
		}
	}

	function toggleCheckFile(fileId: number) {
		if (checkedFileIds.includes(fileId)) {
			checkedFileIds = checkedFileIds.filter((id) => id !== fileId);
		} else if (checkedFileIds.length < 5) {
			checkedFileIds = [...checkedFileIds, fileId];
		} else {
			showToast(t('toast_max_compare'));
		}
	}

	function toggleDupFile(fileId: number) {
		if (selectedDupFileIds.includes(fileId)) {
			selectedDupFileIds = selectedDupFileIds.filter((id) => id !== fileId);
		} else {
			selectedDupFileIds = [...selectedDupFileIds, fileId];
		}
	}

	async function handleBulkDeleteDuplicates() {
		if (!client || selectedDupFileIds.length === 0 || dupDeleteBusy) return;
		const count = selectedDupFileIds.length;
		if (!confirm(t('confirm_bulk_delete', { n: count }))) {
			return;
		}
		dupDeleteBusy = true;
		let deleted = 0;
		let failed = 0;
		for (const fid of [...selectedDupFileIds]) {
			try {
				await client.deleteFile(fid);
				deleted++;
			} catch {
				failed++;
			}
		}
		selectedDupFileIds = [];
		dupDeleteBusy = false;
		showToast(
			failed > 0
				? t('toast_deleted_bulk_fail', { ok: deleted, fail: failed })
				: t('toast_deleted_bulk', { ok: deleted })
		);
		await refreshAll();
	}

	async function handleSafeDeleteFile(fileId: number, filename: string) {
		if (!client) return;
		if (!confirm(t('confirm_delete_file', { name: filename }))) {
			return;
		}
		try {
			await client.deleteFile(fileId);
			showToast(t('toast_file_deleted', { name: filename }));
			await refreshAll();
		} catch (e) {
			showToast(t('toast_delete_err', { msg: (e as Error).message }));
		}
	}

	async function handleDismissDuplicate(pair: DuplicatePair) {
		if (!client) return;
		try {
			await client.dismissDuplicate(pair.file_id_a, pair.file_id_b);
			duplicates = duplicates.filter(
				(d) => !(d.file_id_a === pair.file_id_a && d.file_id_b === pair.file_id_b)
			);
			showToast(t('toast_dup_dismissed'));
		} catch (e) {
			showToast(t('toast_err', { msg: (e as Error).message }));
		}
	}

	async function handleRequestRename(fileId: number, mode: 'heuristic' | 'llm' = 'heuristic') {
		if (!client) return;
		renameBusy = true;
		try {
			const sug = await client.suggestRename(fileId, mode, lang);
			renameSuggestion = sug;
			renameDraft = sug.suggested_filename;
		} catch (e) {
			showToast(t('toast_rename_sug_err', { msg: (e as Error).message }));
		} finally {
			renameBusy = false;
		}
	}

	async function handleApplyRename() {
		if (!client || !renameSuggestion || !renameDraft.trim()) return;
		renameBusy = true;
		try {
			await client.applyRename(renameSuggestion.file_id, renameDraft.trim());
			showToast(t('toast_renamed', { name: renameDraft.trim() }));
			renameSuggestion = null;
			await refreshAll();
			if (query.trim()) await runSearch();
		} catch (e) {
			showToast(t('toast_rename_err', { msg: (e as Error).message }));
		} finally {
			renameBusy = false;
		}
	}

	async function handleRevertRename(historyId: number) {
		if (!client) return;
		try {
			await client.revertRename(historyId);
			showToast(t('toast_reverted'));
			await refreshAll();
			if (query.trim()) await runSearch();
		} catch (e) {
			showToast(t('toast_revert_err', { msg: (e as Error).message }));
		}
	}

	async function handleRevertAllAutoRenames() {
		if (!client || bulkRevertBusy || activeAutoRenameCount === 0) return;
		if (!confirm(t('confirm_revert_all', { n: activeAutoRenameCount }))) {
			return;
		}
		bulkRevertBusy = true;
		try {
			const res = await client.revertAllAutoRenames();
			showToast(t('toast_reverted_bulk', { n: res.reverted_count }));
			await refreshAll();
			if (query.trim()) await runSearch();
		} catch (e) {
			showToast(t('toast_revert_bulk_err', { msg: (e as Error).message }));
		} finally {
			bulkRevertBusy = false;
		}
	}

	async function handleCreateCollection(e: SubmitEvent) {
		e.preventDefault();
		if (!client || !newColName.trim() || !newColQuery.trim()) return;
		newColBusy = true;
		try {
			const created = await client.createCollection(newColName.trim(), newColQuery.trim(), 0.85);
			newColName = '';
			newColQuery = '';
			showNewColForm = false;
			activeCollectionId = created.id;
			showToast(t('toast_col_created', { name: created.name }));
			await refreshAll();
		} catch (err) {
			showToast(t('toast_col_err', { msg: (err as Error).message }));
		} finally {
			newColBusy = false;
		}
	}

	async function handleDeleteCollection(col: VirtualCollection) {
		colContextMenu = null;
		if (!client) return;
		if (!confirm(t('confirm_delete_col', { name: col.name }))) {
			return;
		}
		try {
			await client.deleteCollection(col.id);
			collections = collections.filter((c) => c.id !== col.id);
			if (selectedCollectionFilter === col.id) {
				selectedCollectionFilter = 0;
			}
			if (activeCollectionId === col.id) {
				activeCollectionId = collections[0]?.id ?? null;
			}
			showToast(t('toast_col_removed', { name: col.name }));
		} catch (e) {
			showToast(t('toast_delete_err', { msg: (e as Error).message }));
		}
	}

	async function handleSummarize(fileId: number, filename: string) {
		if (!client) return;
		aiModal = { title: filename, subtitle: t('summarizing'), markdown: '', loading: true };
		try {
			const res = await client.summarizeFile(fileId, lang);
			aiModal = {
				title: res.filename,
				subtitle: `${res.provider} • ${res.model}`,
				markdown: res.markdown,
				loading: false
			};
		} catch (e) {
			aiModal = { title: filename, subtitle: t('error_label'), markdown: '', loading: false, error: (e as Error).message };
		}
	}

	async function handleCompareSelected() {
		if (!client || checkedFileIds.length < 2) return;
		aiModal = { title: t('compare_title', { n: checkedFileIds.length }), subtitle: t('preparing'), markdown: '', loading: true };
		try {
			const res = await client.compareFiles(checkedFileIds, lang);
			aiModal = {
				title: res.files.join(' — '),
				subtitle: `${res.provider} • ${res.model}`,
				markdown: res.markdown,
				loading: false
			};
		} catch (e) {
			aiModal = { title: t('compare_label'), subtitle: t('error_label'), markdown: '', loading: false, error: (e as Error).message };
		}
	}

	async function handleBrowseFolder() {
		const picked = await pickFolder(t('pick_folder_title'));
		if (picked) newRootPath = picked;
	}

	async function handleAddRoot(e: SubmitEvent) {
		e.preventDefault();
		if (!client || !newRootPath.trim()) return;
		newRootBusy = true;
		try {
			const isUNC = newRootPath.trim().startsWith('\\\\');
			await client.addRoot(newRootPath.trim(), isUNC);
			showToast(t('toast_root_added', { path: newRootPath.trim() }));
			newRootPath = '';
			await refreshAll();
		} catch (err) {
			showToast(t('toast_root_add_err', { msg: (err as Error).message }));
		} finally {
			newRootBusy = false;
		}
	}

	async function handleDeleteRoot(id: number) {
		if (!client) return;
		try {
			await client.deleteRoot(id);
			showToast(t('toast_root_removed'));
			await refreshAll();
		} catch (e) {
			showToast(t('toast_err', { msg: (e as Error).message }));
		}
	}

	async function handleToggleAutoRename() {
		if (!client || autoRenameBusy) return;
		const next = !autoRenameEnabled;
		if (next) {
			if (!confirm(t('confirm_auto_rename_global'))) return;
		}
		autoRenameBusy = true;
		try {
			const res = await client.saveGeneralSettings({ auto_rename_enabled: next });
			autoRenameEnabled = res.auto_rename_enabled;
			showToast(autoRenameEnabled ? t('toast_auto_rename_on') : t('toast_auto_rename_off'));
		} catch (e) {
			showToast(t('toast_setting_err', { msg: (e as Error).message }));
		} finally {
			autoRenameBusy = false;
		}
	}

	async function handleToggleRootAutoRename(root: WatchedRoot) {
		if (!client) return;
		const next = !root.auto_rename;
		if (next) {
			if (!confirm(t('confirm_auto_rename_root', { path: root.path }))) return;
		}
		try {
			await client.setRootAutoRename(root.id, next);
			roots = roots.map((r) => (r.id === root.id ? { ...r, auto_rename: next } : r));
			showToast(next ? t('toast_root_ar_on') : t('toast_root_ar_off'));
		} catch (e) {
			showToast(t('toast_update_err', { msg: (e as Error).message }));
		}
	}

	async function handleRefreshOllamaModels() {
		if (!client) return;
		ollamaLoading = true;
		try {
			const list = await client.getOllamaModels(llmConfig.ollama_url);
			ollamaModels = list;
			if (list.length > 0 && !list.includes(llmConfig.ollama_model)) {
				llmConfig.ollama_model = list[0];
			}
			showToast(t('toast_models_found', { n: list.length }));
		} catch (e) {
			showToast(t('toast_ollama_err', { msg: (e as Error).message }));
		} finally {
			ollamaLoading = false;
		}
	}

	async function handleSaveLLMSettings(e: SubmitEvent) {
		e.preventDefault();
		if (!client) return;
		llmSaving = true;
		try {
			await client.saveLLMSettings(llmConfig);
			showToast(t('toast_saved'));
		} catch (err) {
			showToast(t('toast_save_err', { msg: (err as Error).message }));
		} finally {
			llmSaving = false;
		}
	}

	function handleGlobalKeydown(e: KeyboardEvent) {
		if (e.key === 'Escape') {
			if (colContextMenu) {
				colContextMenu = null;
				return;
			}
			if (aiModal) {
				aiModal = null;
				return;
			}
			if (renameSuggestion) {
				renameSuggestion = null;
				return;
			}
			if (selectedIndex >= 0) {
				selectedIndex = -1;
				return;
			}
			void hideWindow();
			return;
		}

		if (activeTab === 'search' && results.length > 0) {
			if (e.key === 'ArrowDown') {
				e.preventDefault();
				selectedIndex = Math.min(results.length - 1, selectedIndex + 1);
				renameSuggestion = null;
			} else if (e.key === 'ArrowUp') {
				e.preventDefault();
				selectedIndex = Math.max(0, selectedIndex - 1);
				renameSuggestion = null;
			} else if (e.key === 'Enter' && document.activeElement !== searchInputEl && selectedResult) {
				void openFile(selectedResult.Path);
			}
		}
	}

	function handleWindowClick() {
		if (colContextMenu) colContextMenu = null;
	}

	onMount(async () => {
		window.addEventListener('keydown', handleGlobalKeydown);
		window.addEventListener('click', handleWindowClick);

		unlistenFocus = await onFocusSearch(() => {
			activeTab = 'search';
			setTimeout(() => searchInputEl?.focus(), 30);
		});

		try {
			const cfg = await waitForDaemonConfig();
			const c = new DaemonClient(cfg);
			client = c;
			daemonStatus = 'connected';
			liveStatusText = t('status_ready');

			await refreshAll();

			closeSSE = c.connectSSE(
				(type, payload) => {
					if (type === 'model_download_progress') {
						modelsReady = false;
						const item = String(payload.item ?? 'Model');
						const downloaded = Number(payload.downloaded_bytes ?? 0);
						const total = Number(payload.total_bytes ?? 0);
						const percent = Number(payload.percent ?? 0);
						modelDownload = { item, downloaded, total, percent };
						liveStatusText = t('status_downloading', { item, pct: Math.round(percent) });
					} else if (type === 'models_ready') {
						modelsReady = true;
						modelDownload = null;
						liveStatusText = t('status_ready');
						void refreshAll();
					} else if (type === 'file_indexed') {
						liveStatusText = t('status_indexed', { name: String(payload.filename ?? '') });
						void refreshAll();
					} else if (type === 'file_moved') {
						liveStatusText = t('status_updated', { name: String(payload.filename ?? '') });
						void refreshAll();
					} else if (type === 'duplicate_found') {
						liveStatusText = t('status_dup_found');
						void refreshAll();
					} else if (type === 'index_completed') {
						liveStatusText = t('status_scan_done', { n: Number(payload.indexed ?? 0) });
						void refreshAll();
					} else if (type === 'auto_rename_completed') {
						liveStatusText = t('status_auto_renamed', { n: Number(payload.renamed_count ?? 0) });
						void refreshAll();
					} else if (type === 'rename_applied' || type === 'rename_reverted') {
						liveStatusText = type === 'rename_applied' ? t('status_rename_applied') : t('status_rename_reverted');
						void refreshAll();
					}
				},
				(connected) => {
					sseConnected = connected;
				}
			);

			setTimeout(() => searchInputEl?.focus(), 50);
		} catch (e) {
			daemonStatus = 'error';
			liveStatusText = t('status_conn_err', { msg: (e as Error).message });
		}
	});

	onDestroy(() => {
		window.removeEventListener('keydown', handleGlobalKeydown);
		window.removeEventListener('click', handleWindowClick);
		closeSSE?.();
		unlistenFocus?.();
	});
</script>

<div class="flex h-screen w-screen flex-col bg-zinc-950 text-zinc-100 select-none">
	<div class="flex min-h-0 flex-1">
		<!-- Minimal Native Sidebar -->
		<aside class="flex w-48 shrink-0 flex-col border-r border-zinc-800/80 bg-zinc-950 p-2 pt-3">
			<nav class="flex flex-1 flex-col gap-0.5 text-[13px]">
				<button
					onclick={() => {
						activeTab = 'search';
						setTimeout(() => searchInputEl?.focus(), 20);
					}}
					class="flex items-center justify-between rounded-md px-2.5 py-1.5 text-left transition {activeTab === 'search'
						? 'bg-zinc-800/90 font-medium text-zinc-100'
						: 'text-zinc-400 hover:bg-zinc-900 hover:text-zinc-200'}"
				>
					<span>{t('nav_search')}</span>
					<span class="text-[10px] text-zinc-500">Alt+Space</span>
				</button>

				<button
					onclick={() => {
						activeTab = 'collections';
						void refreshAll();
					}}
					class="flex items-center justify-between rounded-md px-2.5 py-1.5 text-left transition {activeTab === 'collections'
						? 'bg-zinc-800/90 font-medium text-zinc-100'
						: 'text-zinc-400 hover:bg-zinc-900 hover:text-zinc-200'}"
				>
					<span>{t('nav_collections')}</span>
					<span class="text-[11px] text-zinc-500">{collections.length}</span>
				</button>

				<button
					onclick={() => {
						activeTab = 'duplicates';
						void refreshAll();
					}}
					class="flex items-center justify-between rounded-md px-2.5 py-1.5 text-left transition {activeTab === 'duplicates'
						? 'bg-zinc-800/90 font-medium text-zinc-100'
						: 'text-zinc-400 hover:bg-zinc-900 hover:text-zinc-200'}"
				>
					<span>{t('nav_duplicates')}</span>
					{#if duplicates.length > 0}
						<span class="text-[11px] font-medium text-amber-400">{duplicates.length}</span>
					{:else}
						<span class="text-[11px] text-zinc-500">0</span>
					{/if}
				</button>

				<button
					onclick={() => {
						activeTab = 'rename';
						void refreshAll();
					}}
					class="flex items-center justify-between rounded-md px-2.5 py-1.5 text-left transition {activeTab === 'rename'
						? 'bg-zinc-800/90 font-medium text-zinc-100'
						: 'text-zinc-400 hover:bg-zinc-900 hover:text-zinc-200'}"
				>
					<span>{t('nav_rename')}</span>
					<span class="text-[11px] text-zinc-500">{renameHistory.length}</span>
				</button>

				<div class="my-2 border-t border-zinc-800/70"></div>

				<button
					onclick={() => {
						activeTab = 'settings';
						void refreshAll();
					}}
					class="flex items-center justify-between rounded-md px-2.5 py-1.5 text-left transition {activeTab === 'settings'
						? 'bg-zinc-800/90 font-medium text-zinc-100'
						: 'text-zinc-400 hover:bg-zinc-900 hover:text-zinc-200'}"
				>
					<span>{t('nav_settings')}</span>
					<span class="text-[11px] text-zinc-500">{roots.length}</span>
				</button>
			</nav>

			<!-- Subtle TR / EN quick switch -->
			<div class="mt-2 flex items-center gap-1 border-t border-zinc-800/70 px-1.5 pt-2 text-[11px] text-zinc-500">
				<button
					onclick={() => void setLanguage('tr')}
					class="rounded px-1.5 py-0.5 transition {lang === 'tr' ? 'bg-zinc-800 font-medium text-zinc-200' : 'hover:text-zinc-300'}"
				>
					TR
				</button>
				<span>/</span>
				<button
					onclick={() => void setLanguage('en')}
					class="rounded px-1.5 py-0.5 transition {lang === 'en' ? 'bg-zinc-800 font-medium text-zinc-200' : 'hover:text-zinc-300'}"
				>
					EN
				</button>
			</div>
		</aside>

		<!-- Main Content -->
		<main class="flex min-w-0 flex-1 flex-col overflow-hidden">
			{#if activeTab === 'search'}
				<!-- Clean Search Header -->
				<div class="border-b border-zinc-800/80 px-4 py-3">
					<div class="relative">
						<input
							bind:this={searchInputEl}
							bind:value={query}
							oninput={scheduleSearch}
							onkeydown={(e) => {
								if (e.key === 'Enter') void runSearch();
							}}
							type="text"
							placeholder={t('search_placeholder')}
							class="w-full rounded-md border border-zinc-800 bg-zinc-900/80 px-3.5 py-2.5 text-sm text-zinc-100 placeholder-zinc-500 outline-none focus:border-zinc-600"
						/>
						{#if searching}
							<span class="absolute right-3 top-3 text-xs text-zinc-400">{t('searching')}</span>
						{:else if query.trim() && results.length > 0}
							<span class="absolute right-3 top-3 text-xs text-zinc-500">{t('results_count', { n: results.length })}</span>
						{/if}
					</div>

					<!-- Single-row Non-Empty Category Filter Bar -->
					{#if nonEmptyCollections.length > 0}
						<div class="mt-2.5 flex items-center gap-1.5 overflow-x-auto whitespace-nowrap text-xs">
							<button
								onclick={() => {
									selectedCollectionFilter = 0;
									if (query.trim()) void runSearch();
								}}
								class="rounded-md px-2.5 py-1 transition {selectedCollectionFilter === 0
									? 'bg-zinc-200 font-medium text-zinc-950'
									: 'text-zinc-400 hover:bg-zinc-900 hover:text-zinc-200'}"
							>
								{t('filter_all')}
							</button>
							{#each nonEmptyCollections as col}
								<button
									onclick={() => {
										selectedCollectionFilter = col.id;
										if (query.trim()) void runSearch();
									}}
									class="rounded-md px-2.5 py-1 transition {selectedCollectionFilter === col.id
										? 'bg-zinc-200 font-medium text-zinc-950'
										: 'text-zinc-400 hover:bg-zinc-900 hover:text-zinc-200'}"
								>
									{col.name} <span class="ml-0.5 opacity-60">{col.file_count}</span>
								</button>
							{/each}
						</div>
					{/if}
				</div>

				<!-- Results List + Conditional Right Preview Pane -->
				<div class="flex min-h-0 flex-1">
					<div class="relative overflow-y-auto {selectedResult ? 'w-1/2 border-r border-zinc-800/80' : 'w-full'}">
						{#if checkedFileIds.length >= 2}
							<div class="sticky top-0 z-10 flex items-center justify-between border-b border-zinc-800 bg-zinc-900 px-4 py-2 text-xs">
								<span class="text-zinc-300">{t('selected_files_count', { n: checkedFileIds.length })}</span>
								<div class="flex gap-2">
									<button
										onclick={() => void handleCompareSelected()}
										class="rounded-md bg-indigo-600 px-3 py-1 font-medium text-white hover:bg-indigo-500"
									>
										{t('compare')}
									</button>
									<button
										onclick={() => (checkedFileIds = [])}
										class="rounded-md px-2 py-1 text-zinc-400 hover:text-zinc-200"
									>
										{t('clear')}
									</button>
								</div>
							</div>
						{/if}

						{#if !query.trim()}
							<div class="flex h-full items-center justify-center text-xs text-zinc-500">
								{t('search_empty_prompt')}
							</div>
						{:else if results.length === 0 && !searching}
							<div class="flex h-full items-center justify-center text-xs text-zinc-500">
								{t('search_no_results')}
							</div>
						{:else}
							<div class="divide-y divide-zinc-800/70">
								{#each results as r, i}
									<div
										role="button"
										tabindex="0"
										onclick={() => {
											selectedIndex = i;
											renameSuggestion = null;
										}}
										ondblclick={() => void openFile(r.Path)}
										onkeydown={(e) => {
											if (e.key === 'Enter') {
												selectedIndex = i;
												renameSuggestion = null;
											}
										}}
										class="cursor-pointer px-4 py-3 text-left transition {selectedIndex === i
											? 'bg-zinc-800/70'
											: 'hover:bg-zinc-900/70'}"
									>
										<div class="flex items-center justify-between gap-2">
											<div class="flex min-w-0 items-center gap-2.5">
												<input
													type="checkbox"
													checked={checkedFileIds.includes(r.FileID)}
													onclick={(ev) => {
														ev.stopPropagation();
														toggleCheckFile(r.FileID);
													}}
													class="h-3.5 w-3.5 shrink-0 accent-indigo-500"
												/>
												<span class="truncate text-sm font-medium text-zinc-100">{r.Filename}</span>
											</div>
											{#if r.SemanticScore > 0}
												<span class="shrink-0 text-[11px] text-zinc-400">
													{lang === 'en' ? `${calibrateSimPct(r.SemanticScore)}%` : `%${calibrateSimPct(r.SemanticScore)}`}
												</span>
											{/if}
										</div>
										<div class="mt-1 line-clamp-2 pl-6 text-xs text-zinc-400">
											{@html formatSnippetHtml(r.Snippet)}
										</div>
										<div class="mt-1 flex items-center justify-between gap-2 pl-6 text-[11px] text-zinc-500">
											<span class="truncate">{middleTruncatePath(r.Path, 68)}</span>
											{#if r.PageNum > 0}
												<span class="shrink-0">{t('page_short', { n: r.PageNum })}</span>
											{/if}
										</div>
									</div>
								{/each}
							</div>
						{/if}
					</div>

					<!-- Right Preview Panel (Only shown when a result is selected) -->
					{#if selectedResult}
						<div class="w-1/2 overflow-y-auto p-5">
							<div class="flex flex-col gap-4">
								<div class="flex items-start justify-between gap-3">
									<div class="min-w-0">
										<h2 class="break-all text-base font-semibold text-zinc-100">
											{selectedResult.Filename}
										</h2>
										<div class="mt-0.5 break-all text-xs text-zinc-500">{selectedResult.Path}</div>
									</div>
									<button
										onclick={() => {
											selectedIndex = -1;
											renameSuggestion = null;
										}}
										title={t('close_preview')}
										class="rounded px-2 py-0.5 text-sm text-zinc-500 hover:bg-zinc-800 hover:text-zinc-200"
									>
										×
									</button>
								</div>

								{#if selectedResult.PageNum > 0 || (selectedResult.collections && selectedResult.collections.length > 0)}
									<div class="flex flex-wrap items-center gap-1.5 text-xs text-zinc-400">
										{#if selectedResult.PageNum > 0}
											<span class="rounded border border-zinc-800 bg-zinc-900 px-2 py-0.5">{t('page_full', { n: selectedResult.PageNum })}</span>
										{/if}
										{#each selectedResult.collections || [] as badge}
											<span class="rounded border border-zinc-800 bg-zinc-900 px-2 py-0.5 text-zinc-300">{badge}</span>
										{/each}
									</div>
								{/if}

								<!-- Actions -->
								<div class="flex flex-wrap gap-2">
									<button
										onclick={() => void openFile(selectedResult.Path)}
										class="rounded-md bg-indigo-600 px-3 py-1.5 text-xs font-medium text-white hover:bg-indigo-500"
									>
										{t('open_file')}
									</button>
									<button
										onclick={() => void revealInFolder(selectedResult.Path)}
										class="rounded-md border border-zinc-700 bg-zinc-900 px-3 py-1.5 text-xs text-zinc-200 hover:bg-zinc-800"
									>
										{t('reveal_in_folder')}
									</button>
									<button
										disabled={renameBusy}
										onclick={() => void handleRequestRename(selectedResult.FileID, 'heuristic')}
										class="rounded-md border border-zinc-700 bg-zinc-900 px-3 py-1.5 text-xs text-zinc-200 hover:bg-zinc-800 disabled:opacity-50"
									>
										{t('rename')}
									</button>
									<button
										onclick={() => void handleSummarize(selectedResult.FileID, selectedResult.Filename)}
										class="rounded-md border border-zinc-700 bg-zinc-900 px-3 py-1.5 text-xs text-zinc-200 hover:bg-zinc-800"
									>
										{t('summarize')}
									</button>
								</div>

								{#if renameSuggestion}
									<div class="border-y border-zinc-800 py-3">
										<div class="flex items-center justify-between text-xs text-zinc-400">
											<span>{t('rename_preview')}</span>
											<button
												disabled={renameBusy}
												onclick={() => void handleRequestRename(selectedResult.FileID, 'llm')}
												class="text-[11px] text-zinc-300 underline hover:text-white disabled:opacity-50"
											>
												{t('suggest_with_ai')}
											</button>
										</div>
										<div class="mt-2 rounded-md border border-zinc-800/80 bg-zinc-900/60 px-2.5 py-2 text-xs">
											<span class="break-all text-zinc-400 line-through">{renameSuggestion.current_filename}</span>
											<span class="mx-1.5 text-zinc-500">→</span>
											<span class="break-all font-medium text-zinc-100">{renameDraft || renameSuggestion.suggested_filename}</span>
										</div>
										<div class="mt-2 flex gap-2">
											<input
												bind:value={renameDraft}
												type="text"
												class="flex-1 rounded-md border border-zinc-700 bg-zinc-900 px-2.5 py-1.5 text-xs text-zinc-100 outline-none focus:border-zinc-500"
											/>
											<button
												disabled={renameBusy || !renameDraft.trim()}
												onclick={() => void handleApplyRename()}
												class="rounded-md bg-zinc-100 px-3 py-1.5 text-xs font-medium text-zinc-950 hover:bg-white disabled:opacity-50"
											>
												{t('confirm_and_apply')}
											</button>
											<button
												onclick={() => (renameSuggestion = null)}
												class="rounded-md px-2 py-1.5 text-xs text-zinc-400 hover:text-zinc-200"
											>
												{t('cancel')}
											</button>
										</div>
									</div>
								{/if}

								<div class="border-t border-zinc-800/80 pt-3">
									<p class="select-text whitespace-pre-wrap text-sm leading-relaxed text-zinc-300">
										{@html formatSnippetHtml(selectedResult.Snippet)}
									</p>
								</div>
							</div>
						</div>
					{/if}
				</div>
			{:else if activeTab === 'collections'}
				<!-- Flat Virtual Collections View (Right-click to delete) -->
				<div class="flex min-h-0 flex-1">
					<div class="flex w-64 flex-col border-r border-zinc-800/80">
						<div class="flex items-center justify-between border-b border-zinc-800/80 px-4 py-3">
							<span class="text-sm font-medium text-zinc-200">{t('collections_title')}</span>
							<button
								onclick={() => (showNewColForm = !showNewColForm)}
								class="rounded-md border border-zinc-700 px-2 py-0.5 text-xs text-zinc-300 hover:bg-zinc-800"
							>
								{showNewColForm ? t('cancel') : t('new_btn')}
							</button>
						</div>

						{#if showNewColForm}
							<form onsubmit={handleCreateCollection} class="border-b border-zinc-800/80 bg-zinc-900/40 p-3">
								<input
									bind:value={newColName}
									placeholder={t('col_name_placeholder')}
									class="w-full rounded-md border border-zinc-700 bg-zinc-950 px-2.5 py-1.5 text-xs text-zinc-100 outline-none focus:border-zinc-500"
								/>
								<textarea
									bind:value={newColQuery}
									rows="2"
									placeholder={t('col_query_placeholder')}
									class="mt-2 w-full rounded-md border border-zinc-700 bg-zinc-950 px-2.5 py-1.5 text-xs text-zinc-100 outline-none focus:border-zinc-500"
								></textarea>
								<button
									type="submit"
									disabled={newColBusy}
									class="mt-2 w-full rounded-md bg-zinc-100 py-1.5 text-xs font-medium text-zinc-950 hover:bg-white disabled:opacity-50"
								>
									{newColBusy ? t('creating') : t('create')}
								</button>
							</form>
						{/if}

						<div class="flex-1 divide-y divide-zinc-800/60 overflow-y-auto">
							{#each collections as col}
								<button
									onclick={() => (activeCollectionId = col.id)}
									oncontextmenu={(ev) => {
										ev.preventDefault();
										colContextMenu = { x: ev.clientX, y: ev.clientY, col };
									}}
									class="flex w-full items-center justify-between px-4 py-2.5 text-left text-sm transition {activeCollection?.id === col.id
										? 'bg-zinc-800/80 font-medium text-zinc-100'
										: 'text-zinc-300 hover:bg-zinc-900/70'}"
								>
									<span class="truncate pr-2">{col.name}</span>
									<span class="text-xs text-zinc-500">{col.file_count}</span>
								</button>
							{/each}
						</div>
						<div class="border-t border-zinc-800/70 px-4 py-2 text-[11px] text-zinc-500">
							{t('right_click_to_remove')}
						</div>
					</div>

					<div class="flex-1 overflow-y-auto">
						{#if activeCollection}
							<div class="border-b border-zinc-800/80 px-5 py-3">
								<h2 class="text-sm font-semibold text-zinc-100">{activeCollection.name}</h2>
								<p class="mt-0.5 text-xs text-zinc-500">{activeCollection.seed_query}</p>
							</div>
							{#if !activeCollection.files || activeCollection.files.length === 0}
								<div class="py-12 text-center text-xs text-zinc-500">
									{t('col_empty')}
								</div>
							{:else}
								<div class="divide-y divide-zinc-800/70">
									{#each activeCollection.files as f}
										<div class="flex items-center justify-between gap-3 px-5 py-2.5 hover:bg-zinc-900/60">
											<div class="min-w-0">
												<div class="truncate text-sm text-zinc-100">{f.Filename}</div>
												<div class="truncate text-xs text-zinc-500">{middleTruncatePath(f.Path, 76)}</div>
											</div>
											<div class="flex shrink-0 items-center gap-2 text-xs">
												<button
													onclick={() => void openFile(f.Path)}
													class="rounded-md border border-zinc-700 px-2.5 py-1 text-zinc-200 hover:bg-zinc-800"
												>
													{t('open_short')}
												</button>
												<button
													onclick={() => void revealInFolder(f.Path)}
													class="rounded-md border border-zinc-800 px-2.5 py-1 text-zinc-400 hover:bg-zinc-800 hover:text-zinc-200"
												>
													{t('folder_short')}
												</button>
											</div>
										</div>
									{/each}
								</div>
							{/if}
						{/if}
					</div>
				</div>
			{:else if activeTab === 'duplicates'}
				<!-- Flat Duplicates List with Middle-Truncated Paths + Multi-Select Bulk Delete -->
				<div class="flex flex-1 flex-col overflow-hidden">
					<div class="flex items-center justify-between border-b border-zinc-800/80 px-5 py-3">
						<div>
							<h1 class="text-sm font-semibold text-zinc-100">{t('duplicates_title')}</h1>
							<p class="text-xs text-zinc-500">{t('duplicates_desc')}</p>
						</div>
						{#if selectedDupFileIds.length > 0}
							<div class="flex items-center gap-2">
								<button
									disabled={dupDeleteBusy}
									onclick={() => void handleBulkDeleteDuplicates()}
									class="rounded-md bg-rose-600 px-3 py-1.5 text-xs font-medium text-white hover:bg-rose-500 disabled:opacity-50"
								>
									{dupDeleteBusy ? t('deleting') : t('delete_selected', { n: selectedDupFileIds.length })}
								</button>
								<button
									onclick={() => (selectedDupFileIds = [])}
									class="rounded-md border border-zinc-700 px-2.5 py-1.5 text-xs text-zinc-300 hover:bg-zinc-800"
								>
									{t('clear')}
								</button>
							</div>
						{/if}
					</div>

					<div class="flex-1 overflow-y-auto">
						{#if duplicates.length === 0}
							<div class="py-16 text-center text-xs text-zinc-500">
								{t('duplicates_empty')}
							</div>
						{:else}
							<div class="divide-y divide-zinc-800/80">
								{#each duplicates as pair}
									<div class="px-5 py-3.5">
										<div class="mb-2 flex items-center justify-between text-xs">
											<span class="text-zinc-400">
												{pair.match_type === 'exact_hash'
													? t('exact_copy')
													: t('very_similar', { pct: Math.round(pair.similarity * 100) })}
											</span>
											<button
												onclick={() => void handleDismissDuplicate(pair)}
												class="text-zinc-500 hover:text-zinc-300"
											>
												{t('dismiss')}
											</button>
										</div>

										<div class="divide-y divide-zinc-800/50 border-l-2 border-zinc-800 pl-3">
											{#each [
												{ id: pair.file_id_a, name: pair.filename_a, path: pair.path_a },
												{ id: pair.file_id_b, name: pair.filename_b, path: pair.path_b }
											] as item}
												<div class="flex items-center justify-between gap-3 py-2">
													<label class="flex min-w-0 cursor-pointer items-center gap-2.5">
														<input
															type="checkbox"
															checked={selectedDupFileIds.includes(item.id)}
															onchange={() => toggleDupFile(item.id)}
															class="h-3.5 w-3.5 shrink-0 accent-rose-500"
														/>
														<div class="min-w-0">
															<div class="truncate text-sm text-zinc-100">{item.name}</div>
															<div class="truncate text-xs text-zinc-500" title={item.path}>
																{middleTruncatePath(item.path, 72)}
															</div>
														</div>
													</label>
													<div class="flex shrink-0 items-center gap-2 text-xs">
														<button
															onclick={() => void revealInFolder(item.path)}
															class="rounded-md border border-zinc-800 px-2 py-1 text-zinc-400 hover:bg-zinc-800 hover:text-zinc-200"
														>
															{t('reveal_in_folder')}
														</button>
														<button
															onclick={() => void handleSafeDeleteFile(item.id, item.name)}
															class="rounded-md px-2 py-1 text-rose-400 hover:bg-rose-500/15"
														>
															{t('delete')}
														</button>
													</div>
												</div>
											{/each}
										</div>
									</div>
								{/each}
							</div>
						{/if}
					</div>
				</div>
			{:else if activeTab === 'rename'}
				<!-- Flat Rename History (old_name -> new_name, folder below) -->
				<div class="flex flex-1 flex-col overflow-hidden">
					<div class="flex items-center justify-between border-b border-zinc-800/80 px-5 py-3">
						<div>
							<h1 class="text-sm font-semibold text-zinc-100">{t('rename_history_title')}</h1>
							<p class="text-xs text-zinc-500">{t('rename_history_desc')}</p>
						</div>
						{#if activeAutoRenameCount > 0}
							<button
								disabled={bulkRevertBusy}
								onclick={() => void handleRevertAllAutoRenames()}
								class="rounded-md border border-zinc-700 bg-zinc-900 px-3 py-1.5 text-xs font-medium text-zinc-200 hover:bg-zinc-800 disabled:opacity-50"
							>
								{bulkRevertBusy ? t('reverting') : t('revert_all_auto', { n: activeAutoRenameCount })}
							</button>
						{/if}
					</div>

					<div class="flex-1 overflow-y-auto">
						{#if renameHistory.length === 0}
							<div class="py-16 text-center text-xs text-zinc-500">
								{t('rename_history_empty')}
							</div>
						{:else}
							<div class="divide-y divide-zinc-800/70">
								{#each renameHistory as h}
									<div class="flex items-center justify-between gap-4 px-5 py-3">
										<div class="min-w-0">
											<div class="flex flex-wrap items-center gap-1.5 text-sm">
												<span class="text-zinc-400 line-through">{baseName(h.old_path)}</span>
												<span class="text-zinc-600">→</span>
												<span class="font-medium text-zinc-100">{baseName(h.new_path)}</span>
											</div>
											<div class="mt-0.5 truncate text-xs text-zinc-500" title={dirName(h.new_path)}>
												{middleTruncatePath(dirName(h.new_path), 76)} • {formatDate(h.applied_at)} • {formatRenameSource(h.suggested_by)}
												{#if h.status === 'reverted'}
													• {t('reverted_tag')}
												{/if}
											</div>
										</div>
										{#if h.status === 'applied'}
											<button
												onclick={() => void handleRevertRename(h.id)}
												class="shrink-0 rounded-md border border-zinc-700 px-2.5 py-1 text-xs text-zinc-200 hover:bg-zinc-800"
											>
												{t('revert')}
											</button>
										{/if}
									</div>
								{/each}
							</div>
						{/if}
					</div>
				</div>
			{:else if activeTab === 'settings'}
				<!-- Clean Settings View -->
				<div class="flex-1 overflow-y-auto px-6 py-5">
					<div class="flex items-baseline justify-between border-b border-zinc-800/80 pb-3">
						<h1 class="text-sm font-semibold text-zinc-100">{t('settings_title')}</h1>
						{#if stats}
							<span class="text-xs text-zinc-400">{t('indexed_files_stat', { n: stats.indexed_count })}</span>
						{/if}
					</div>

					<p class="mt-3 text-xs text-zinc-500">{t('privacy_note')}</p>

					<!-- Language Setting -->
					<section class="mt-5 border-b border-zinc-800/70 pb-5">
						<div class="flex items-center justify-between gap-4">
							<div>
								<div class="text-sm font-medium text-zinc-200">{t('language_label')}</div>
								<p class="mt-0.5 text-xs text-zinc-500">{t('language_desc')}</p>
							</div>
							<select
								value={lang}
								onchange={(e) => void setLanguage((e.currentTarget.value === 'en' ? 'en' : 'tr') as Lang)}
								class="rounded-md border border-zinc-700 bg-zinc-900 px-2.5 py-1.5 text-xs text-zinc-100 outline-none"
							>
								<option value="tr">Türkçe</option>
								<option value="en">English</option>
							</select>
						</div>
					</section>

					<!-- Watched Folders -->
					<section class="mt-6">
						<h2 class="text-xs font-semibold uppercase tracking-wider text-zinc-400">{t('watched_folders_heading')}</h2>
						<form onsubmit={handleAddRoot} class="mt-2.5 flex gap-2">
							<input
								bind:value={newRootPath}
								placeholder={t('folder_path_placeholder')}
								class="flex-1 rounded-md border border-zinc-800 bg-zinc-900 px-3 py-1.5 text-xs text-zinc-100 outline-none focus:border-zinc-600"
							/>
							<button
								type="button"
								onclick={() => void handleBrowseFolder()}
								class="rounded-md border border-zinc-700 bg-zinc-900 px-3 py-1.5 text-xs text-zinc-200 hover:bg-zinc-800"
							>
								{t('browse')}
							</button>
							<button
								type="submit"
								disabled={newRootBusy}
								class="rounded-md bg-zinc-100 px-3.5 py-1.5 text-xs font-medium text-zinc-950 hover:bg-white disabled:opacity-50"
							>
								{t('add')}
							</button>
						</form>

						<div class="mt-3 divide-y divide-zinc-800/70 border-y border-zinc-800/70">
							{#each roots as r}
								<div class="flex items-center justify-between gap-3 py-2.5">
									<div class="min-w-0 pr-3">
										<div class="truncate text-sm text-zinc-200">{r.path}</div>
										<div class="text-[11px] text-zinc-500">
											{r.is_network ? t('network_share') : t('local_folder')}
										</div>
									</div>
									<div class="flex shrink-0 items-center gap-4">
										<label class="flex cursor-pointer items-center gap-1.5 text-xs text-zinc-400 hover:text-zinc-200">
											<input
												type="checkbox"
												checked={r.auto_rename}
												onchange={() => void handleToggleRootAutoRename(r)}
												class="h-3.5 w-3.5 accent-indigo-500"
											/>
											<span>{t('auto_rename_checkbox')}</span>
										</label>
										<button
											onclick={() => void handleDeleteRoot(r.id)}
											class="text-xs text-zinc-400 hover:text-rose-400"
										>
											{t('remove')}
										</button>
									</div>
								</div>
							{/each}
						</div>
					</section>

					<!-- Auto-Rename Setting -->
					<section class="mt-6 border-b border-zinc-800/70 pb-5">
						<div class="flex items-center justify-between gap-4">
							<div>
								<div class="text-sm font-medium text-zinc-200">{t('auto_rename_title')}</div>
								<p class="mt-1 text-xs text-zinc-500">{t('auto_rename_desc')}</p>
							</div>
							<button
								type="button"
								role="switch"
								aria-label={t('auto_rename_title')}
								aria-checked={autoRenameEnabled}
								disabled={autoRenameBusy}
								onclick={() => void handleToggleAutoRename()}
								class="relative inline-flex h-5 w-9 shrink-0 cursor-pointer items-center rounded-full transition-colors disabled:opacity-50 {autoRenameEnabled
									? 'bg-indigo-600'
									: 'bg-zinc-700'}"
							>
								<span
									class="inline-block h-3.5 w-3.5 transform rounded-full bg-white transition-transform {autoRenameEnabled
										? 'translate-x-5'
										: 'translate-x-1'}"
								></span>
							</button>
						</div>
					</section>

					<!-- Optional AI Assistant Settings -->
					<form onsubmit={handleSaveLLMSettings} class="mt-6">
						<div class="flex items-center justify-between">
							<div>
								<h2 class="text-sm font-medium text-zinc-200">{t('llm_title')}</h2>
								<p class="mt-0.5 text-xs text-zinc-500">{t('llm_desc')}</p>
							</div>
							<select
								bind:value={llmConfig.provider}
								class="rounded-md border border-zinc-700 bg-zinc-900 px-2.5 py-1.5 text-xs text-zinc-100 outline-none"
							>
								<option value="none">{t('llm_off')}</option>
								<option value="ollama">{t('llm_ollama')}</option>
								<option value="openai">{t('llm_openai')}</option>
							</select>
						</div>

						{#if llmConfig.provider === 'ollama'}
							<div class="mt-3 grid grid-cols-2 gap-3">
								<div>
									<label for="ollama-url" class="text-[11px] text-zinc-400">{t('server_url')}</label>
									<input
										id="ollama-url"
										bind:value={llmConfig.ollama_url}
										class="mt-1 w-full rounded-md border border-zinc-800 bg-zinc-900 px-2.5 py-1.5 text-xs text-zinc-100 outline-none focus:border-zinc-600"
									/>
								</div>
								<div>
									<div class="flex items-center justify-between">
										<label for="ollama-model" class="text-[11px] text-zinc-400">{t('model')}</label>
										<button
											type="button"
											disabled={ollamaLoading}
											onclick={() => void handleRefreshOllamaModels()}
											class="text-[11px] text-zinc-300 underline hover:text-white"
										>
											{ollamaLoading ? t('refreshing') : t('list_models')}
										</button>
									</div>
									{#if ollamaModels.length > 0}
										<select
											id="ollama-model"
											bind:value={llmConfig.ollama_model}
											class="mt-1 w-full rounded-md border border-zinc-800 bg-zinc-900 px-2.5 py-1.5 text-xs text-zinc-100 outline-none"
										>
											{#each ollamaModels as m}
												<option value={m}>{m}</option>
											{/each}
										</select>
									{:else}
										<input
											id="ollama-model"
											bind:value={llmConfig.ollama_model}
											class="mt-1 w-full rounded-md border border-zinc-800 bg-zinc-900 px-2.5 py-1.5 text-xs text-zinc-100 outline-none focus:border-zinc-600"
										/>
									{/if}
								</div>
							</div>
						{:else if llmConfig.provider === 'openai'}
							<div class="mt-3 grid grid-cols-3 gap-3">
								<div>
									<label for="oa-url" class="text-[11px] text-zinc-400">{t('base_url')}</label>
									<input
										id="oa-url"
										bind:value={llmConfig.openai_base_url}
										class="mt-1 w-full rounded-md border border-zinc-800 bg-zinc-900 px-2.5 py-1.5 text-xs text-zinc-100 outline-none"
									/>
								</div>
								<div>
									<label for="oa-key" class="text-[11px] text-zinc-400">{t('api_key')}</label>
									<input
										id="oa-key"
										type="password"
										bind:value={llmConfig.openai_api_key}
										placeholder="sk-..."
										class="mt-1 w-full rounded-md border border-zinc-800 bg-zinc-900 px-2.5 py-1.5 text-xs text-zinc-100 outline-none"
									/>
								</div>
								<div>
									<label for="oa-model" class="text-[11px] text-zinc-400">{t('model')}</label>
									<input
										id="oa-model"
										bind:value={llmConfig.openai_model}
										class="mt-1 w-full rounded-md border border-zinc-800 bg-zinc-900 px-2.5 py-1.5 text-xs text-zinc-100 outline-none"
									/>
								</div>
							</div>
						{/if}

						<div class="mt-3 flex justify-end">
							<button
								type="submit"
								disabled={llmSaving}
								class="rounded-md bg-zinc-100 px-3.5 py-1.5 text-xs font-medium text-zinc-950 hover:bg-white disabled:opacity-50"
							>
								{llmSaving ? t('saving') : t('save')}
							</button>
						</div>
					</form>
				</div>
			{/if}
		</main>
	</div>

	<!-- Right-Click Context Menu for Virtual Collections -->
	{#if colContextMenu}
		<div
			style="left: {colContextMenu.x}px; top: {colContextMenu.y}px;"
			class="fixed z-50 min-w-44 rounded-md border border-zinc-700 bg-zinc-900 py-1 text-xs shadow-xl"
		>
			<button
				onclick={() => colContextMenu && void handleDeleteCollection(colContextMenu.col)}
				class="block w-full px-3 py-1.5 text-left text-rose-400 hover:bg-zinc-800"
			>
				{t('remove_col_menu', { name: colContextMenu.col.name })}
			</button>
		</div>
	{/if}

	<!-- First-Run Model Download Progress Banner -->
	{#if modelDownload || !modelsReady}
		<div class="border-t border-zinc-800 bg-zinc-900 px-4 py-2 text-xs">
			<div class="flex items-center justify-between text-zinc-300">
				<span>{t('first_run_setup', { item: modelDownload?.item ?? t('loading_models') })}</span>
				{#if modelDownload && modelDownload.total > 0}
					<span class="font-mono text-zinc-400">
						{(modelDownload.downloaded / (1024 * 1024)).toFixed(1)} / {(modelDownload.total / (1024 * 1024)).toFixed(1)} MB
					</span>
				{/if}
			</div>
			<div class="mt-1.5 h-1 w-full overflow-hidden rounded-full bg-zinc-800">
				<div
					class="h-full bg-indigo-500 transition-all duration-200"
					style="width: {modelDownload ? Math.max(4, Math.min(100, modelDownload.percent)) : 15}%"
				></div>
			</div>
		</div>
	{/if}

	<!-- Summarize / Compare Modal -->
	{#if aiModal}
		<div class="fixed inset-0 z-50 flex items-center justify-center bg-black/70 p-6">
			<div class="flex max-h-[82vh] w-full max-w-2xl flex-col rounded-lg border border-zinc-700 bg-zinc-900 shadow-2xl">
				<div class="flex items-center justify-between border-b border-zinc-800 px-4 py-3">
					<div class="min-w-0">
						<h3 class="truncate text-sm font-semibold text-zinc-100">{aiModal.title}</h3>
						<div class="text-[11px] text-zinc-400">{aiModal.subtitle}</div>
					</div>
					<button
						onclick={() => (aiModal = null)}
						class="rounded px-2 py-1 text-xs text-zinc-400 hover:bg-zinc-800 hover:text-zinc-200"
					>
						{t('close')}
					</button>
				</div>
				<div class="flex-1 overflow-y-auto px-5 py-4 text-sm leading-relaxed text-zinc-300 select-text">
					{#if aiModal.loading}
						<div class="py-10 text-center text-xs text-zinc-400">{t('preparing')}</div>
					{:else if aiModal.error}
						<div class="text-xs text-rose-300">{aiModal.error}</div>
					{:else}
						<div>{@html renderSimpleMarkdown(aiModal.markdown)}</div>
					{/if}
				</div>
			</div>
		</div>
	{/if}

	<!-- Minimal Bottom Status Bar -->
	<footer class="flex h-7 shrink-0 items-center justify-between border-t border-zinc-800/80 bg-zinc-950 px-3.5 text-[11px] text-zinc-500">
		<div class="flex items-center gap-2">
			<span
				class="h-1.5 w-1.5 rounded-full {sseConnected
					? 'bg-emerald-500'
					: daemonStatus === 'error'
						? 'bg-rose-500'
						: 'bg-amber-400'}"
			></span>
			<span>{liveStatusText}</span>
		</div>
		<div class="flex items-center gap-3">
			{#if toastMsg}
				<span class="text-zinc-200">{toastMsg}</span>
			{/if}
			{#if stats}
				<span>{t('files_count_footer', { n: stats.indexed_count })}</span>
			{/if}
		</div>
	</footer>
</div>
