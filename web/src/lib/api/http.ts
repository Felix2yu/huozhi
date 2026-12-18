/**
 * HTTP 客户端 - 标准传输核心 + huozhi 业务兼容层
 * - 标准副本 http-client.ts 负责超时、外部信号合并、Response 读取与统一错误形状
 * - 本模块保留 Bearer token、/api 前缀、{ code,message,data } envelope 与离线请求队列
 */

import { ApiError as CoreApiError, createHttpClient, type ResponseContext } from './http-client';

export interface ApiResp<T = unknown> {
	code: number;
	message?: string;
	data?: T;
}

export interface QueueItem {
	id: string;
	method: 'POST' | 'PUT' | 'DELETE' | 'PATCH';
	url: string;
	data?: unknown;
	timestamp: number;
	retries: number;
}

const QUEUE_KEY = 'hz_offline_queue_v1';
const TOKEN_KEY = 'hz_token';

// 认证检查专用短超时（5秒），避免卡住页面
const AUTH_TIMEOUT = 5000;
const DEFAULT_TIMEOUT = 30000;

function getToken(): string | null {
	if (typeof localStorage === 'undefined') return null;
	return localStorage.getItem(TOKEN_KEY);
}

function setToken(token: string): void {
	localStorage.setItem(TOKEN_KEY, token);
}

function removeToken(): void {
	localStorage.removeItem(TOKEN_KEY);
}

function isOnline(): boolean {
	return typeof navigator !== 'undefined' && navigator.onLine;
}

function isMutating(method: string): boolean {
	return ['POST', 'PUT', 'DELETE', 'PATCH'].includes(method.toUpperCase());
}

// 负数错误码表示「本地产生」，与服务端返回的 code 区分开
export const ERR_OFFLINE_QUEUED = -1;
export const ERR_ABORTED = -2;
export const ERR_TIMEOUT = -3;
export const ERR_BAD_RESPONSE = -4;

// 不进离线队列的端点前缀。
//
// 判定标准不是「重不重要」，而是「暂存重放有没有意义」：
//   - /api-key：结果必须当场展示给用户（key 只出现一次），且重放会重新生成、
//     让已配置到客户端的旧 key 失效；
//   - /auth：登录/注册/改密的响应是一次性凭证，重放无意义；
//   - /io/import：重放会造成账单重复导入。
const NON_QUEUEABLE_PREFIXES = ['/api/api-key', '/api/auth', '/api/io/import'];

function isQueueable(url: string): boolean {
	const path = url.split('?')[0];
	return !NON_QUEUEABLE_PREFIXES.some((p) => path.startsWith(p));
}

// 离线队列 -----------------------------

function loadQueue(): QueueItem[] {
	try {
		const raw = localStorage.getItem(QUEUE_KEY);
		return raw ? JSON.parse(raw) : [];
	} catch {
		return [];
	}
}

function saveQueue(items: QueueItem[]): void {
	try {
		localStorage.setItem(QUEUE_KEY, JSON.stringify(items));
	} catch {
		/* localStorage 不可用时队列仅驻内存，下次请求会重写 */
	}
}

function enqueueOffline(item: Omit<QueueItem, 'id' | 'timestamp' | 'retries'>): void {
	const items = loadQueue();
	items.push({
		...item,
		id: `${Date.now()}-${Math.random().toString(36).slice(2, 8)}`,
		timestamp: Date.now(),
		retries: 0
	});
	saveQueue(items);
	window.dispatchEvent(new CustomEvent('hz:queue-changed'));
}

export function queueCount(): number {
	return loadQueue().length;
}

export function clearQueue(): void {
	saveQueue([]);
	window.dispatchEvent(new CustomEvent('hz:queue-changed'));
}

export function subscribeQueue(cb: () => void): () => void {
	const handler = () => cb();
	window.addEventListener('hz:queue-changed', handler);
	return () => window.removeEventListener('hz:queue-changed', handler);
}

export async function replayQueue(): Promise<{ ok: number; remaining: number }> {
	const items = loadQueue();
	let ok = 0;

	for (const item of items) {
		if (!isOnline()) break;
		try {
			const res = await fetch(item.url, {
				method: item.method,
				headers: {
					'Content-Type': 'application/json',
					...(getToken() ? { Authorization: `Bearer ${getToken()}` } : {})
				},
				body: item.data != null ? JSON.stringify(item.data) : undefined
			});
			if (res.ok) {
				const fresh = loadQueue().find((i) => i.id === item.id);
				if (fresh) {
					saveQueue(loadQueue().filter((i) => i.id !== item.id));
				}
				ok++;
			}
		} catch {
			break;
		}
	}
	window.dispatchEvent(new CustomEvent('hz:queue-changed'));
	return { ok, remaining: queueCount() };
}

// 请求函数 -----------------------------

export interface RequestOptions extends RequestInit {
	params?: Record<string, unknown>;
	timeout?: number;
}

export class ApiError extends Error {
	constructor(
		public code: number,
		message: string,
		public status?: number
	) {
		super(message);
		this.name = 'ApiError';
	}
}

function isEnvelope(value: unknown): value is ApiResp<unknown> {
	return typeof value === 'object' && value !== null && 'code' in value;
}

function resolveErrorMessage(ctx: ResponseContext): string {
	if (ctx.status === 401) return '登录已过期';
	if (!ctx.jsonOk || !isEnvelope(ctx.json)) {
		return '服务响应异常，请检查后端服务是否正常';
	}
	return ctx.json.message || '请求失败';
}

function resolveErrorCode(ctx: ResponseContext): number {
	if (ctx.status === 401) return 401;
	if (!ctx.jsonOk || !isEnvelope(ctx.json)) return ERR_BAD_RESPONSE;
	return typeof ctx.json.code === 'number' ? ctx.json.code : ctx.status;
}

function normalizeEnvelope<T>(ctx: ResponseContext): T {
	if (!ctx.jsonOk || !isEnvelope(ctx.json)) {
		throw new ApiError(ERR_BAD_RESPONSE, '服务响应异常，请检查后端服务是否正常', ctx.status);
	}
	if (ctx.json.code !== 0) {
		throw new ApiError(ctx.json.code, ctx.json.message || '请求失败', ctx.status);
	}
	return ctx.json.data as T;
}

const coreHttpClient = createHttpClient({
	credentials: 'same-origin',
	onUnauthorized: () => removeToken(),
	resolveErrorMessage,
	resolveErrorCode,
	normalize: normalizeEnvelope
});

function buildUrl(path: string, params?: Record<string, unknown>): string {
	// 必须用 '/api/'（带尾斜杠）判断：'/api-key' 同样满足 startsWith('/api')，
	// 漏掉尾斜杠会让所有 /api-* 开头的请求拼成 /api-key 打到根路径，
	// 命中后端 SPA fallback 返回 index.html，最终被误判成断网（详见 OFFLINE_QUEUED 事故）。
	let url = path.startsWith('/api/') ? path : `/api${path}`;
	if (params && Object.keys(params).length) {
		const searchParams = new URLSearchParams();
		for (const [k, v] of Object.entries(params)) {
			if (v !== undefined && v !== null && v !== '') {
				searchParams.append(k, String(v));
			}
		}
		const qs = searchParams.toString();
		if (qs) url += (url.includes('?') ? '&' : '?') + qs;
	}
	return url;
}

function buildHeaders(headers?: HeadersInit): Record<string, string> {
	const finalHeaders: Record<string, string> = {
		'Content-Type': 'application/json',
		...(headers as Record<string, string>)
	};
	const token = getToken();
	if (token) finalHeaders['Authorization'] = `Bearer ${token}`;
	return finalHeaders;
}

async function request<T>(path: string, options: RequestOptions = {}): Promise<T> {
	const { params, timeout = DEFAULT_TIMEOUT, headers, signal: external, ...rest } = options;

	// 认证端点使用短超时，避免卡死页面
	const isAuthEndpoint = path === '/auth/me' || path === '/api/auth/me';
	const effectiveTimeout = isAuthEndpoint ? AUTH_TIMEOUT : timeout;
	const url = buildUrl(path, params);
	const finalHeaders = buildHeaders(headers);

	let coreNetworkError: CoreApiError | null = null;

	try {
		return await coreHttpClient.request<T>(url, {
			...rest,
			headers: finalHeaders,
			timeoutMs: effectiveTimeout,
			signal: external ?? undefined
		});
	} catch (err) {
		// 被上层主动取消：既不是网络故障也不是业务错误，绝不能入离线队列。
		if (external?.aborted) {
			throw new ApiError(ERR_ABORTED, 'ABORTED');
		}

		// 成功响应也必须是约定 JSON envelope；旧实现的 res.json() SyntaxError 映射保持不变。
		if (err instanceof SyntaxError) {
			throw new ApiError(ERR_BAD_RESPONSE, '服务响应异常，请检查后端服务是否正常');
		}

		if (err instanceof ApiError) {
			// normalize 中已按旧业务错误形状构造，直接保留。
			throw err;
		}

		if (err instanceof CoreApiError) {
			if (err.status === 0) {
				if (err.code === 'TIMEOUT') {
					throw new ApiError(
						ERR_TIMEOUT,
						`请求超时（${Math.round(effectiveTimeout / 1000)} 秒），请稍后重试`
					);
				}
				if (err.code === 'ABORTED') {
					throw new ApiError(ERR_ABORTED, 'ABORTED');
				}
				coreNetworkError = err;
			} else {
				throw new ApiError(
					typeof err.code === 'number' ? err.code : Number(err.code ?? err.status),
					err.message,
					err.status
				);
			}
		}

		// 离线写操作入队。
		// 只在真正的网络断开（fetch 抛出非 ApiError 的错误，或 navigator.onLine=false）时入队；
		// HTTP 4xx/5xx 与业务 code != 0 是服务端正常返回，不应入队。
		const isOffline = !isOnline();
		const isNetworkError = coreNetworkError !== null || !(err instanceof ApiError);
		if ((isOffline || isNetworkError) && isMutating(options.method || 'GET') && isQueueable(url)) {
			const failure = coreNetworkError ? new TypeError(coreNetworkError.message) : err;
			// 原始错误只进控制台，便于用 DevTools 区分「真断网」与「代理/证书/跨域」等伪离线。
			console.warn('[http] 请求失败，已暂存到离线队列：', url, failure);
			enqueueOffline({
				method: (options.method as QueueItem['method']) || 'POST',
				url,
				data: options.body ? JSON.parse(String(options.body)) : undefined
			});
			throw new ApiError(ERR_OFFLINE_QUEUED, '网络不可用，操作已暂存，恢复网络后会自动同步');
		}

		if (coreNetworkError) {
			// 兼容旧调用方对原生 TypeError message/类型的依赖（如一次性 API Key 请求）。
			throw new TypeError(coreNetworkError.message, { cause: err });
		}

		throw err;
	}
}

// 快捷方法
export const http = {
	get: <T>(path: string, options: RequestOptions = {}) =>
		request<T>(path, { ...options, method: 'GET' }),

	post: <T>(path: string, data?: unknown, options: RequestOptions = {}) =>
		request<T>(path, {
			...options,
			method: 'POST',
			body: data != null ? JSON.stringify(data) : undefined
		}),

	put: <T>(path: string, data?: unknown, options: RequestOptions = {}) =>
		request<T>(path, {
			...options,
			method: 'PUT',
			body: data != null ? JSON.stringify(data) : undefined
		}),

	patch: <T>(path: string, data?: unknown, options: RequestOptions = {}) =>
		request<T>(path, {
			...options,
			method: 'PATCH',
			body: data != null ? JSON.stringify(data) : undefined
		}),

	delete: <T>(path: string, options: RequestOptions = {}) =>
		request<T>(path, { ...options, method: 'DELETE' }),

	setToken,
	removeToken,
	getToken,
	replayQueue,
	clearQueue,
	queueCount
};

export default http;
