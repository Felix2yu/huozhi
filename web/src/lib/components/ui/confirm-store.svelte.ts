/**
 * 全局确认对话框状态。
 *
 * 用 Promise<boolean> 替代 window.confirm：业务事件处理器仍可写成线性 async 流程，
 * 但焦点陷阱、Esc、滚动锁、初始焦点与焦点归还全部由 ConfirmHost 统一实现。
 */

export interface ConfirmDialogOptions {
	title?: string;
	message: string;
	/** 危险操作：初始焦点落在取消按钮，确认按钮使用 destructive 样式。 */
	danger?: boolean;
	confirmText?: string;
	cancelText?: string;
}

interface PendingConfirm extends Required<Omit<ConfirmDialogOptions, 'title'>> {
	id: number;
	title?: string;
	resolve: (value: boolean) => void;
}

let pending = $state<PendingConfirm | null>(null);
let trigger: HTMLElement | null = null;
let nextId = 1;

export const confirmState = {
	get pending() {
		return pending;
	}
};

export function getConfirmTrigger(): HTMLElement | null {
	return trigger;
}

export function confirmDialog(
	input: string | ConfirmDialogOptions,
	extraOptions?: Omit<ConfirmDialogOptions, 'message'>
): Promise<boolean> {
	const options: ConfirmDialogOptions =
		typeof input === 'string' ? { message: input, ...extraOptions } : input;
	trigger =
		typeof document !== 'undefined' && document.activeElement instanceof HTMLElement
			? document.activeElement
			: null;

	return new Promise<boolean>((resolve) => {
		pending = {
			id: nextId++,
			title: options.title,
			message: options.message,
			danger: options.danger ?? false,
			confirmText: options.confirmText ?? '确定',
			cancelText: options.cancelText ?? '取消',
			resolve
		};
	});
}

export function resolveConfirm(value: boolean): void {
	const current = pending;
	pending = null;
	current?.resolve(value);
}
