import { invoke } from '@tauri-apps/api/core';
import { listen, type UnlistenFn } from '@tauri-apps/api/event';
import { open as openDialog } from '@tauri-apps/plugin-dialog';

export interface DaemonConfig {
	addr: string;
	token: string;
}

export interface SearchResult {
	FileID: number;
	Path: string;
	Filename: string;
	Ext: string;
	PageNum: number;
	Score: number;
	FTSScore: number;
	SemanticScore: number;
	MatchSource: 'hybrid' | 'semantic' | 'fts' | string;
	Snippet: string;
	collections: string[];
}

export interface SearchResponse {
	query: string;
	mode: string;
	elapsed_ms: number;
	count: number;
	results: SearchResult[];
}

export interface CollectionFileItem {
	FileID: number;
	Filename: string;
	Path: string;
	Score: number;
}

export interface VirtualCollection {
	id: number;
	name: string;
	kind: string;
	seed_query: string;
	threshold: number;
	file_count: number;
	files?: CollectionFileItem[];
}

export interface DuplicatePair {
	file_id_a: number;
	path_a: string;
	filename_a: string;
	file_id_b: number;
	path_b: string;
	filename_b: string;
	match_type: 'exact_hash' | 'semantic_near' | string;
	similarity: number;
	dismissed: boolean;
	detected_at: number;
}

export interface RenameSuggestion {
	file_id: number;
	current_path: string;
	current_filename: string;
	suggested_filename: string;
	suggested_path: string;
	extracted_date: string;
	category_label: string;
	extracted_title: string;
	suggested_by: string;
}

export interface RenameHistoryRecord {
	id: number;
	file_id: number;
	old_path: string;
	new_path: string;
	suggested_by: string;
	status: 'applied' | 'reverted' | string;
	applied_at: number;
	reverted_at?: number;
}

export interface WatchedRoot {
	id: number;
	path: string;
	is_network: boolean;
	poll_interval_s: number;
	enabled: boolean;
	auto_rename: boolean;
	created_at: number;
}

export interface IndexStats {
	db_path: string;
	sqlite_vec: string;
	root_count: number;
	file_count: number;
	indexed_count: number;
	failed_count: number;
	chunk_count: number;
	vec_chunk_count: number;
	vec_file_count: number;
	collection_count: number;
	total_bytes: number;
}

export interface HealthResponse {
	status: string;
	embedder_ready: boolean;
	ocr_ready: boolean;
	models_ready: boolean;
	models_status: string;
}

export interface LLMConfig {
	provider: 'none' | 'ollama' | 'openai' | string;
	ollama_url: string;
	ollama_model: string;
	openai_base_url: string;
	openai_api_key: string;
	openai_model: string;
}

export interface AISummaryResponse {
	file_id: number;
	filename: string;
	provider: string;
	model: string;
	markdown: string;
}

export interface AICompareResponse {
	files: string[];
	provider: string;
	model: string;
	markdown: string;
}

export function isTauriRuntime(): boolean {
	return typeof window !== 'undefined' && '__TAURI_INTERNALS__' in window;
}

export async function waitForDaemonConfig(): Promise<DaemonConfig> {
	if (!isTauriRuntime()) {
		// Browser dev fallback (e.g. vite dev with manually started sfos-daemon)
		return {
			addr: 'http://127.0.0.1:47831',
			token: localStorage.getItem('sfos_dev_token') || ''
		};
	}

	const existing = await invoke<DaemonConfig | null>('get_daemon_config');
	if (existing && existing.addr && existing.token) {
		return existing;
	}

	return new Promise<DaemonConfig>((resolve) => {
		let unlisten: UnlistenFn | null = null;
		const timer = setInterval(async () => {
			try {
				const cfg = await invoke<DaemonConfig | null>('get_daemon_config');
				if (cfg && cfg.addr && cfg.token) {
					clearInterval(timer);
					unlisten?.();
					resolve(cfg);
				}
			} catch {
				// retry
			}
		}, 300);

		listen<DaemonConfig>('sfos://daemon-ready', (ev) => {
			if (ev.payload?.addr && ev.payload?.token) {
				clearInterval(timer);
				unlisten?.();
				resolve(ev.payload);
			}
		}).then((fn) => {
			unlisten = fn;
		});
	});
}

export async function openFile(path: string): Promise<void> {
	if (isTauriRuntime()) {
		await invoke('open_file', { path });
	}
}

export async function revealInFolder(path: string): Promise<void> {
	if (isTauriRuntime()) {
		await invoke('reveal_in_folder', { path });
	}
}

export async function hideWindow(): Promise<void> {
	if (isTauriRuntime()) {
		await invoke('hide_window');
	}
}

export async function pickFolder(title = 'İzlenecek Klasörü Seçin'): Promise<string | null> {
	if (!isTauriRuntime()) return null;
	const selected = await openDialog({ directory: true, multiple: false, title });
	return typeof selected === 'string' ? selected : null;
}

export async function onFocusSearch(cb: () => void): Promise<UnlistenFn> {
	if (!isTauriRuntime()) return () => {};
	return listen('sfos://focus-search', () => cb());
}

export class DaemonClient {
	constructor(public readonly config: DaemonConfig) {}

	private async request<T>(path: string, init?: RequestInit): Promise<T> {
		const res = await fetch(`${this.config.addr}${path}`, {
			...init,
			headers: {
				'Content-Type': 'application/json',
				'X-SFOS-Token': this.config.token,
				...(init?.headers || {})
			}
		});
		const data = await res.json().catch(() => ({}));
		if (!res.ok) {
			throw new Error(data.error || `HTTP ${res.status}`);
		}
		return data as T;
	}

	search(q: string, mode: 'hybrid' | 'semantic' | 'vector' | 'fts', limit = 20, collectionId?: number) {
		const apiMode = mode === 'semantic' ? 'vector' : mode;
		const params = new URLSearchParams({ q, mode: apiMode, limit: String(limit) });
		if (collectionId && collectionId > 0) {
			params.set('collection_id', String(collectionId));
		}
		return this.request<SearchResponse>(`/api/v1/search?${params.toString()}`);
	}

	async getCollections(withFiles = true): Promise<VirtualCollection[]> {
		const res = await this.request<{ collections: VirtualCollection[] }>(
			`/api/v1/collections?files=${withFiles ? 'true' : 'false'}`
		);
		return res.collections || [];
	}

	createCollection(name: string, seedQuery: string, threshold = 0.85) {
		return this.request<VirtualCollection>('/api/v1/collections', {
			method: 'POST',
			body: JSON.stringify({ name, seed_query: seedQuery, threshold })
		});
	}

	deleteCollection(id: number) {
		return this.request<{ status: string; id: number }>('/api/v1/collections/delete', {
			method: 'POST',
			body: JSON.stringify({ id })
		});
	}

	async getDuplicates(): Promise<DuplicatePair[]> {
		const res = await this.request<{ duplicates: DuplicatePair[] }>('/api/v1/duplicates');
		return res.duplicates || [];
	}

	dismissDuplicate(fileIdA: number, fileIdB: number) {
		return this.request('/api/v1/duplicates/dismiss', {
			method: 'POST',
			body: JSON.stringify({ file_id_a: fileIdA, file_id_b: fileIdB })
		});
	}

	deleteFile(fileId: number) {
		return this.request('/api/v1/files/delete', {
			method: 'POST',
			body: JSON.stringify({ file_id: fileId })
		});
	}

	suggestRename(fileId: number, mode: 'heuristic' | 'llm' = 'heuristic', lang: 'tr' | 'en' = 'tr') {
		return this.request<RenameSuggestion>(`/api/v1/rename/suggest?mode=${mode}`, {
			method: 'POST',
			body: JSON.stringify({ file_id: fileId, mode, lang })
		});
	}

	applyRename(fileId: number, newFilename: string) {
		return this.request<RenameHistoryRecord>('/api/v1/rename/apply', {
			method: 'POST',
			body: JSON.stringify({ file_id: fileId, new_filename: newFilename })
		});
	}

	revertRename(historyId: number) {
		return this.request<RenameHistoryRecord>('/api/v1/rename/revert', {
			method: 'POST',
			body: JSON.stringify({ history_id: historyId })
		});
	}

	revertAllAutoRenames() {
		return this.request<{ reverted_count: number; failed_count: number; errors: string[] }>(
			'/api/v1/rename/revert-all',
			{ method: 'POST' }
		);
	}

	getGeneralSettings() {
		return this.request<{ auto_rename_enabled: boolean; language?: 'tr' | 'en' }>('/api/v1/settings');
	}

	saveGeneralSettings(opts: { auto_rename_enabled?: boolean; language?: 'tr' | 'en' }) {
		return this.request<{ auto_rename_enabled: boolean; language?: 'tr' | 'en' }>('/api/v1/settings', {
			method: 'POST',
			body: JSON.stringify(opts)
		});
	}

	async getRenameHistory(): Promise<RenameHistoryRecord[]> {
		const res = await this.request<{ history: RenameHistoryRecord[] }>('/api/v1/rename/history');
		return res.history || [];
	}

	async getRoots(): Promise<WatchedRoot[]> {
		const res = await this.request<{ roots: WatchedRoot[] }>('/api/v1/roots');
		return res.roots || [];
	}

	addRoot(path: string, isNetwork: boolean) {
		return this.request<WatchedRoot>('/api/v1/roots', {
			method: 'POST',
			body: JSON.stringify({ path, is_network: isNetwork })
		});
	}

	deleteRoot(id: number) {
		return this.request('/api/v1/roots/delete', {
			method: 'POST',
			body: JSON.stringify({ id })
		});
	}

	setRootAutoRename(id: number, autoRename: boolean) {
		return this.request<{ id: number; auto_rename: boolean }>('/api/v1/roots/auto-rename', {
			method: 'POST',
			body: JSON.stringify({ id, auto_rename: autoRename })
		});
	}

	getStats() {
		return this.request<IndexStats>('/api/v1/stats');
	}

	getHealth() {
		return this.request<HealthResponse>('/api/v1/health');
	}

	getLLMSettings() {
		return this.request<{ config: LLMConfig; has_api_key: boolean }>('/api/v1/settings/llm');
	}

	saveLLMSettings(cfg: LLMConfig) {
		return this.request<{ status: string }>('/api/v1/settings/llm', {
			method: 'POST',
			body: JSON.stringify(cfg)
		});
	}

	async getOllamaModels(url?: string): Promise<string[]> {
		const qs = url ? `?url=${encodeURIComponent(url)}` : '';
		const res = await this.request<{ models: string[] }>(`/api/v1/ai/ollama/models${qs}`);
		return res.models || [];
	}

	summarizeFile(fileId: number, lang: 'tr' | 'en' = 'tr') {
		return this.request<AISummaryResponse>('/api/v1/ai/summarize', {
			method: 'POST',
			body: JSON.stringify({ file_id: fileId, lang })
		});
	}

	compareFiles(fileIds: number[], lang: 'tr' | 'en' = 'tr') {
		return this.request<AICompareResponse>('/api/v1/ai/compare', {
			method: 'POST',
			body: JSON.stringify({ file_ids: fileIds, lang })
		});
	}

	connectSSE(
		onEvent: (type: string, payload: Record<string, unknown>) => void,
		onState: (connected: boolean) => void
	): () => void {
		const url = `${this.config.addr}/api/v1/events?token=${encodeURIComponent(this.config.token)}`;
		const es = new EventSource(url);

		const eventNames = [
			'connected',
			'model_download_progress',
			'models_ready',
			'file_indexed',
			'file_moved',
			'file_missing',
			'file_deleted',
			'duplicate_found',
			'rename_applied',
			'rename_reverted',
			'auto_rename_completed',
			'collection_created',
			'collection_deleted',
			'index_completed'
		];

		es.onopen = () => onState(true);
		es.onerror = () => onState(false);

		for (const name of eventNames) {
			es.addEventListener(name, (ev: Event) => {
				try {
					const payload = JSON.parse((ev as MessageEvent).data || '{}');
					onEvent(name, payload);
				} catch {
					onEvent(name, {});
				}
			});
		}

		return () => es.close();
	}
}
