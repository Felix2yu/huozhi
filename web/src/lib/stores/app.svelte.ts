/** 全局应用状态 - Svelte 5 runes */
import {
	http,
	ApiError,
	ERR_ABORTED,
	ERR_OFFLINE_QUEUED,
	ERR_TIMEOUT
} from '#lib/api/http';
import { privacyStore } from '#lib/stores/privacy';
import type { User, BookView, Category, Tag, Account } from '#lib/types';

const BOOK_ID_KEY = 'hz_book_id';
const USER_CACHE_KEY = 'hz_user';

function persistUser(u: User | null): void {
	if (typeof localStorage === 'undefined') return;
	try {
		if (u) localStorage.setItem(USER_CACHE_KEY, JSON.stringify(u));
		else localStorage.removeItem(USER_CACHE_KEY);
	} catch {
		/* localStorage 不可用时忽略 */
	}
}

function readCachedUser(): User | null {
	if (typeof localStorage === 'undefined') return null;
	try {
		const raw = localStorage.getItem(USER_CACHE_KEY);
		return raw ? (JSON.parse(raw) as User) : null;
	} catch {
		return null;
	}
}

/** 断网/超时/请求被取消属于「连不上」，不应据此清掉本地登录态。 */
function isNetworkFailure(e: unknown): boolean {
	if (typeof navigator !== 'undefined' && navigator.onLine === false) return true;
	if (e instanceof TypeError) return true;
	if (e instanceof ApiError) {
		return (
			e.status === 0 ||
			e.code === ERR_TIMEOUT ||
			e.code === ERR_ABORTED ||
			e.code === ERR_OFFLINE_QUEUED
		);
	}
	return false;
}

// ===== 状态 =====
let user = $state<User | null>(null);
let token = $state<string | null>(null);
let isAuth = $state<boolean>(false);
const loading = $state<boolean>(false);

// 初始化 token
if (typeof localStorage !== 'undefined') {
	token = localStorage.getItem('hz_token');
	isAuth = !!token;
}

let books = $state<BookView[]>([]);
let currentBookId = $state<number>(
	typeof localStorage !== 'undefined' ? Number(localStorage.getItem(BOOK_ID_KEY) || 0) : 0
);

let categories = $state<{
	expense: Category[];
	income: Category[];
	system: Category[];
}>({ expense: [], income: [], system: [] });

let tags = $state<Tag[]>([]);
let accounts = $state<Account[]>([]);
let listVersion = $state<number>(0);

// ===== Actions =====
function bumpListVersion() {
	listVersion++;
}

function setTokenAndAuth(newToken: string, u: User) {
	http.setToken(newToken);
	token = newToken;
	user = u;
	isAuth = true;
	persistUser(u);
}

function logout() {
	http.removeToken();
	token = null;
	user = null;
	isAuth = false;
	persistUser(null);
	books = [];
	currentBookId = 0;
	bookPrefApplied = false; // 下次登录重新应用默认账本偏好
	if (typeof localStorage !== 'undefined') {
		localStorage.removeItem(BOOK_ID_KEY);
	}
}

async function checkAuth(): Promise<boolean> {
	if (!token) return false;
	try {
		const u = await http.get<User>('/auth/me');
		user = u;
		persistUser(u);
		// 隐私模式以服务端为准（多设备间保持一致）
		privacyStore.hydrate(u.hide_amounts);
		return true;
	} catch (e) {
		// 只有明确的 401/登录失效才清会话；离线或服务暂不可用时保留本地登录态，
		// 让页面用 Service Worker 缓存的只读数据继续工作，恢复联网后自动校正。
		const unauthorized =
			e instanceof ApiError && (e.status === 401 || e.code === 401);
		if (!unauthorized && isNetworkFailure(e)) {
			const cached = readCachedUser();
			if (cached) {
				user = cached;
				privacyStore.hydrate(cached.hide_amounts);
			}
			return true;
		}
		logout();
		return false;
	}
}

// 默认账本偏好只在本次会话首次拉账本时生效，
// 避免 WS 同步 / 清空数据后的 loadBooks 把用户中途切回偏好账本
let bookPrefApplied = false;

async function loadBooks(): Promise<void> {
	try {
		const list = await http.get<BookView[]>('/books');
		books = list;

		// 打开应用优先落到用户偏好的默认账本（未设置 / 已归档则退回 Book.is_default）
		const prefId = user?.default_book_id || 0;
		if (!bookPrefApplied) {
			bookPrefApplied = true;
			const pref = prefId ? list.find((b) => b.id === prefId) : undefined;
			if (pref) {
				currentBookId = pref.id;
				if (typeof localStorage !== 'undefined') {
					localStorage.setItem(BOOK_ID_KEY, String(pref.id));
				}
			}
		}

		// 验证 currentBookId
		if (currentBookId !== 0 && !list.some((b) => b.id === currentBookId)) {
			currentBookId = 0;
		}
		if (
			!currentBookId &&
			typeof localStorage !== 'undefined' &&
			localStorage.getItem(BOOK_ID_KEY) !== '0'
		) {
			const def = list.find((b) => b.is_default) || list[0];
			if (def) {
				currentBookId = def.id;
				localStorage.setItem(BOOK_ID_KEY, String(def.id));
			}
		}
	} catch (e) {
		console.warn('[app] loadBooks failed', e);
	}
}

function setCurrentBook(id: number) {
	currentBookId = id;
	if (typeof localStorage !== 'undefined') {
		localStorage.setItem(BOOK_ID_KEY, String(id));
	}
	loadDictionaries(id);
}

/**
 * 写入操作应使用的「具体账本」。
 *
 * currentBookId === 0 表示「全部账本」——它只对读取有意义（后端会按用户聚合所有账本）。
 * 新建 / 修改记录必须落到某个具体账本，否则后端 `book_id` 的 required 校验会直接
 * 返回「参数错误」，或者把数据写进 book_id=0 的孤儿账本（在任何单一账本里都看不到）。
 */
function effectiveBookId(): number {
	if (currentBookId) return currentBookId;
	const fallback = books.find((b) => b.is_default) || books.find((b) => !b.is_archived) || books[0];
	return fallback?.id ?? 0;
}

async function loadDictionaries(bookId?: number): Promise<void> {
	const bid = bookId !== undefined ? bookId : currentBookId;
	try {
		const [cats, tagsRes, accsRes] = await Promise.allSettled([
			http.get<{ expense: Category[]; income: Category[]; system: Category[] }>('/categories', {
				params: { book_id: bid }
			}),
			http.get<Tag[]>('/tags'),
			http.get<{ accounts: Account[] }>('/accounts', {
				params: { book_id: bid, include_archived: 0 }
			})
		]);

		if (cats.status === 'fulfilled') {
			const flatten = (list?: Category[]): Category[] =>
				(list || []).flatMap((c: any) => (c.children?.length ? [c, ...c.children] : [c]));
			const c = cats.value;
			categories = {
				expense: flatten(c.expense),
				income: flatten(c.income),
				system: flatten(c.system)
			};
		}
		if (tagsRes.status === 'fulfilled') tags = tagsRes.value;
		if (accsRes.status === 'fulfilled') accounts = accsRes.value.accounts || [];
	} catch (e) {
		console.warn('[app] loadDictionaries failed', e);
	}
}

export const appStore = {
	// state getters
	get user() {
		return user;
	},
	get token() {
		return token;
	},
	get isAuth() {
		return isAuth;
	},
	get loading() {
		return loading;
	},
	get books() {
		return books;
	},
	get currentBookId() {
		return currentBookId;
	},
	get categories() {
		return categories;
	},
	get tags() {
		return tags;
	},
	get accounts() {
		return accounts;
	},
	get listVersion() {
		return listVersion;
	},

	// actions
	bumpListVersion,
	setTokenAndAuth,
	logout,
	checkAuth,
	loadBooks,
	setCurrentBook,
	effectiveBookId,
	loadDictionaries
};
