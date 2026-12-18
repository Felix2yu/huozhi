<script lang="ts">
	import { confirmDialog } from '#lib/components/ui/confirm-store.svelte';
	import Button from '#lib/components/ui/Button.svelte';
	import Card from '#lib/components/ui/Card.svelte';
	import CardContent from '#lib/components/ui/CardContent.svelte';
	import Badge from '#lib/components/ui/Badge.svelte';
	import Progress from '#lib/components/ui/Progress.svelte';
	import Dialog from '#lib/components/ui/Dialog.svelte';
	import Input from '#lib/components/ui/Input.svelte';
	import Label from '#lib/components/ui/Label.svelte';
	import { budgetApi } from '#lib/api/modules/budgets';
	import { appStore } from '#lib/stores/app';
	import { hzToast } from '#lib/components/ui/toast';
	import { formatMoney } from '#lib/utils/format';
	import type { BudgetView } from '#lib/types';
	import { Plus, Target, AlertTriangle, Pencil, Trash2, RefreshCw } from '@lucide/svelte';

	let budgets = $state<BudgetView[]>([]);
	let loading = $state(true);
	let recalcAllLoading = $state(false);

	// Dialog state
	let showDialog = $state(false);
	let editingBudget = $state<BudgetView | null>(null);
	let categoryId = $state<number>(0);
	let amount = $state('');
	let periodType = $state<'monthly' | 'yearly'>('monthly');
	let alertRate = $state('80');
	let rollOver = $state(false);
	// 起止日期留空时由后端按周期类型自动推导（C2：此前前端完全不传，后端 required 校验必然 400）
	let startDate = $state('');
	let endDate = $state('');
	let saving = $state(false);

	async function loadData() {
		loading = true;
		try {
			// book_id 传 0 表示「全部账本」，后端会按用户聚合所有账本
			budgets = await budgetApi.list({ book_id: appStore.currentBookId || 0 });
		} catch {
			/* 加载失败保留空态，页面另有空态提示 */
		} finally {
			// 必须结束加载态，否则页面会永久停在骨架屏
			loading = false;
		}
	}

	// 账本切换（含切到「全部账本」=0）时重新加载
	$effect(() => {
		void appStore.currentBookId;
		loadData();
	});

	const overBudgetCount = $derived(budgets.filter((b) => b.is_over_budget).length);

	const PERIOD_LABELS: Record<string, string> = {
		monthly: '月度',
		yearly: '年度',
		custom: '自定义'
	};
	/** 周期文案。此前只判断 monthly，custom 周期会被误标成「年度」 */
	function periodLabel(p?: string): string {
		return PERIOD_LABELS[p ?? ''] ?? '自定义';
	}
	/** 结束日期早于今天 → 该期已过期（滚动出的新一期会另起一条） */
	function isExpired(b: BudgetView): boolean {
		const end = (b.end_date || '').slice(0, 10);
		if (!end) return false;
		return end < new Date().toISOString().slice(0, 10);
	}

	function openNew() {
		editingBudget = null;
		categoryId = appStore.categories.expense[0]?.id || 0;
		amount = '';
		periodType = 'monthly';
		alertRate = '80';
		rollOver = false;
		startDate = '';
		endDate = '';
		showDialog = true;
	}

	function openEdit(budget: BudgetView) {
		editingBudget = budget;
		categoryId = budget.category_id;
		// 后端 Money 类型 JSON 序列化已是「元」，直接使用，勿再 /100
		amount = String(budget.amount ?? 0);
		periodType = budget.period_type as 'monthly' | 'yearly';
		alertRate = String(Math.round(budget.alert_rate * 100));
		rollOver = !!budget.roll_over;
		startDate = (budget.start_date || '').slice(0, 10);
		endDate = (budget.end_date || '').slice(0, 10);
		showDialog = true;
	}

	async function handleSave() {
		const amt = parseFloat(amount);
		if (!amt || amt <= 0) {
			hzToast.warning('请输入有效金额');
			return;
		}
		// 允许 category_id = 0（总预算）—— 弹窗里本来就有「全部分类」选项，
		// 旧代码却又强制要求选分类，导致总预算永远建不了。

		saving = true;
		try {
			const data: Record<string, unknown> = {
				category_id: categoryId,
				amount: amt,
				period_type: periodType,
				alert_rate: parseInt(alertRate) / 100,
				roll_over: rollOver,
				book_id: appStore.effectiveBookId()
			};
			// 日期可不传：后端会按 period_type + 用户账期起始日自动推导区间
			if (startDate) data.start_date = startDate;
			if (endDate) data.end_date = endDate;

			if (editingBudget) {
				await budgetApi.update(editingBudget.id, data);
				hzToast.success('预算已更新');
			} else {
				await budgetApi.create(data);
				hzToast.success('预算已创建');
			}
			showDialog = false;
			await loadData();
		} catch (e: any) {
			hzToast.error(e.message || '保存失败');
		} finally {
			saving = false;
		}
	}

	// B2：手动重算已用金额（对账用）
	async function handleRecalc(budget?: BudgetView) {
		try {
			if (budget) {
				await budgetApi.recalc(budget.id);
				hzToast.success('已按流水重算');
			} else {
				recalcAllLoading = true;
				await budgetApi.recalcAll();
				hzToast.success('全部预算已重算');
			}
			await loadData();
		} catch (e: any) {
			hzToast.error(e.message || '重算失败');
		} finally {
			recalcAllLoading = false;
		}
	}

	async function handleDelete(budget: BudgetView) {
		const catName =
			appStore.categories.expense.find((c) => c.id === budget.category_id)?.name || '全部分类';
		if (
			!(await confirmDialog(`确定删除「${catName}」的预算？`, {
				title: '删除预算',
				danger: true,
				confirmText: '删除'
			}))
		)
			return;
		try {
			await budgetApi.remove(budget.id);
			hzToast.success('已删除');
			await loadData();
		} catch (e: any) {
			hzToast.error(e.message || '删除失败');
		}
	}
</script>

<svelte:head>
	<title>预算管理 · 货殖</title>
</svelte:head>

<div class="space-y-6">
	<!-- 汇总 -->
	{#if overBudgetCount > 0}
		<Card class="border-destructive/50 bg-destructive/5">
			<CardContent class="flex items-center gap-3 px-4 py-3">
				<AlertTriangle class="text-destructive" size={20} />
				<div class="flex-1 text-sm">
					{overBudgetCount} 个预算已超额，注意控制支出！
				</div>
			</CardContent>
		</Card>
	{/if}

	<div class="flex items-center justify-between">
		<h2 class="text-sm font-medium">预算（周期到期后系统会自动生成下一期）</h2>
		<div class="flex items-center gap-2">
			<Button
				size="sm"
				variant="outline"
				onclick={() => handleRecalc()}
				disabled={recalcAllLoading || budgets.length === 0}
			>
				<RefreshCw size={14} class={recalcAllLoading ? 'animate-spin' : ''} />
				全部重算
			</Button>
			<Button size="sm" onclick={openNew}>
				<Plus size={16} />
				新增预算
			</Button>
		</div>
	</div>

	{#if loading}
		<div class="grid gap-3 md:grid-cols-2">
			{#each [1, 2] as i (i)}
				<div class="h-32 animate-pulse rounded-xl bg-muted"></div>
			{/each}
		</div>
	{:else if budgets.length === 0}
		<Card>
			<div class="py-16 text-center">
				<Target size={32} class="mx-auto mb-3 text-muted-foreground opacity-50" />
				<p class="text-sm text-muted-foreground">还没有设置任何预算</p>
				<p class="mt-1 text-xs text-muted-foreground">设置预算帮助你控制支出</p>
			</div>
		</Card>
	{:else}
		<div class="grid gap-3 md:grid-cols-2">
			{#each budgets as budget (budget.id)}
				<Card class="group transition">
					<CardContent class="p-4">
						<div class="mb-2 flex items-start justify-between">
							<div class="min-w-0">
								<div class="truncate font-medium">
									{appStore.categories.expense.find((c) => c.id === budget.category_id)?.name ||
										'全部分类'}
								</div>
								<div class="text-xs text-muted-foreground">
									{periodLabel(budget.period_type)}预算
									{#if isExpired(budget)}
										· <span class="text-muted-foreground">已过期</span>
									{/if}
								</div>
							</div>
							<div class="flex items-center gap-1">
								{#if isExpired(budget)}
									<Badge variant="outline">已过期</Badge>
								{:else if budget.is_over_budget}
									<Badge variant="destructive">已超额</Badge>
								{:else if budget.usage_rate >= budget.alert_rate}
									<Badge variant="secondary">接近超限</Badge>
								{/if}
								<button
									class="rounded p-1 opacity-0 transition group-hover:opacity-100 hover:bg-accent"
									onclick={() => openEdit(budget)}
								>
									<Pencil size={14} class="text-muted-foreground" />
								</button>
								<button
									class="rounded p-1 opacity-0 transition group-hover:opacity-100 hover:bg-destructive/10"
									onclick={() => handleDelete(budget)}
								>
									<Trash2 size={14} class="text-destructive" />
								</button>
							</div>
						</div>

						<!-- C18：后端 usage_rate 是 0~1 的比率，此前直接当百分比用，
						     进度条几乎永远贴着 0 -->
						<Progress value={Math.min((budget.usage_rate ?? 0) * 100, 100)} />

						<div class="mt-3 flex items-end justify-between">
							<div class="text-sm">
								<span class="font-semibold tabular-nums">
									{formatMoney(budget.used_amount)}
								</span>
								<span class="text-muted-foreground"> / {formatMoney(budget.amount)}</span>
							</div>
							<div class="text-xs text-muted-foreground">
								剩余 {formatMoney(Math.max(0, budget.remaining))}
							</div>
						</div>

						<div
							class="mt-2 flex items-center justify-between border-t pt-2 text-xs text-muted-foreground"
						>
							<span>
								{(budget.start_date || '').slice(0, 10)} ~ {(budget.end_date || '').slice(0, 10)}
							</span>
							<button
								class="inline-flex items-center gap-1 hover:text-foreground"
								onclick={() => handleRecalc(budget)}
								title="按当前流水重新计算已用金额"
							>
								<RefreshCw size={12} /> 重算
							</button>
						</div>
					</CardContent>
				</Card>
			{/each}
		</div>
	{/if}
</div>

<!-- 新增/编辑 Dialog -->
<Dialog bind:open={showDialog}>
	<div class="space-y-4">
		<h3 class="text-lg font-semibold">
			{editingBudget ? '编辑预算' : '新增预算'}
		</h3>

		<div class="space-y-2">
			<Label>分类</Label>
			<select
				class="flex h-9 w-full rounded-md border border-input bg-transparent px-3 py-1 text-sm shadow-sm focus:ring-1 focus:ring-ring focus:outline-none"
				bind:value={categoryId}
			>
				<option value={0}>全部分类</option>
				{#each appStore.categories.expense as cat (cat.id)}
					<option value={cat.id}>{cat.icon || '📁'} {cat.name}</option>
				{/each}
			</select>
		</div>

		<div class="space-y-2">
			<Label>预算金额</Label>
			<div class="relative">
				<span class="absolute top-1/2 left-3 -translate-y-1/2 text-muted-foreground">¥</span>
				<Input class="pl-8" type="number" step="0.01" placeholder="0.00" bind:value={amount} />
			</div>
		</div>

		<div class="grid grid-cols-2 gap-4">
			<div class="space-y-2">
				<Label>起始日期（可留空）</Label>
				<Input type="date" bind:value={startDate} />
			</div>
			<div class="space-y-2">
				<Label>结束日期（可留空）</Label>
				<Input type="date" bind:value={endDate} />
			</div>
		</div>
		<p class="-mt-2 text-xs text-muted-foreground">
			留空时按所选周期自动填充（月度按账期起始日、年度按 1 月 1 日）
		</p>

		<div class="grid grid-cols-2 gap-4">
			<div class="space-y-2">
				<Label>周期</Label>
				<select
					class="flex h-9 w-full rounded-md border border-input bg-transparent px-3 py-1 text-sm shadow-sm focus:ring-1 focus:ring-ring focus:outline-none"
					bind:value={periodType}
				>
					<option value="monthly">月度</option>
					<option value="yearly">年度</option>
				</select>
			</div>
			<div class="space-y-2">
				<Label>告警阈值 (%)</Label>
				<Input type="number" min={1} max={100} bind:value={alertRate} />
			</div>
		</div>

		<label class="flex items-center gap-2 text-sm">
			<input type="checkbox" bind:checked={rollOver} class="rounded border-input" />
			结余滚入下一期
		</label>

		<div class="flex justify-end gap-2 pt-2">
			<Button variant="outline" onclick={() => (showDialog = false)}>取消</Button>
			<Button onclick={handleSave} disabled={saving}>
				{saving ? '保存中...' : '保存'}
			</Button>
		</div>
	</div>
</Dialog>
