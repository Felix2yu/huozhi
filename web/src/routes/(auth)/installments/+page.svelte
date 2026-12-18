<script lang="ts">
	import { confirmDialog } from '#lib/components/ui/confirm-store.svelte';
	import { onMount } from 'svelte';
	import Button from '#lib/components/ui/Button.svelte';
	import Card from '#lib/components/ui/Card.svelte';
	import CardContent from '#lib/components/ui/CardContent.svelte';
	import Progress from '#lib/components/ui/Progress.svelte';
	import Dialog from '#lib/components/ui/Dialog.svelte';
	import Input from '#lib/components/ui/Input.svelte';
	import Label from '#lib/components/ui/Label.svelte';
	import AccountSelect from '#lib/components/AccountSelect.svelte';
	import { installmentApi } from '#lib/api/modules/installments';
	import { appStore } from '#lib/stores/app';
	import { hzToast } from '#lib/components/ui/toast';
	import { formatMoney, formatDate } from '#lib/utils/format';
	import type { Installment } from '#lib/types';
	import { Plus, CreditCard, Trash2 } from '@lucide/svelte';

	let list = $state<Installment[]>([]);
	let loading = $state(true);

	// Dialog state
	let showDialog = $state(false);
	let name = $state('');
	let totalAmount = $state('');
	let totalMonths = $state('');
	let monthlyAmount = $state('');
	let interestAmount = $state('');
	let categoryId = $state<number>(0);
	let accountId = $state<number>(0);
	let firstRepayDate = $state('');
	let saving = $state(false);

	async function loadData() {
		loading = true;
		try {
			list = await installmentApi.list();
		} catch {
			/* 加载失败保留空态，页面另有空态提示 */
		}
		loading = false;
	}

	onMount(loadData);

	function openNew() {
		name = '';
		totalAmount = '';
		totalMonths = '';
		monthlyAmount = '';
		interestAmount = '0';
		categoryId = appStore.categories.expense[0]?.id || 0;
		accountId = appStore.accounts[0]?.id || 0;
		firstRepayDate = new Date().toISOString().split('T')[0];
		showDialog = true;
	}

	async function handleSave() {
		const total = parseFloat(totalAmount);
		const months = parseInt(totalMonths);
		const monthly = parseFloat(monthlyAmount);

		if (!name.trim()) {
			hzToast.warning('请输入名称');
			return;
		}
		if (!total || total <= 0) {
			hzToast.warning('请输入总金额');
			return;
		}
		if (!months || months <= 0) {
			hzToast.warning('请输入分期期数');
			return;
		}

		saving = true;
		try {
			await installmentApi.create({
				name: name.trim(),
				total_amount: total,
				total_months: months,
				monthly_amount: monthly || total / months,
				interest_amount: parseFloat(interestAmount) || 0,
				category_id: categoryId,
				account_id: accountId,
				first_repay_date: firstRepayDate,
				book_id: appStore.effectiveBookId()
			});
			hzToast.success('分期已创建');
			showDialog = false;
			await loadData();
		} catch (e: any) {
			hzToast.error(e.message || '创建失败');
		} finally {
			saving = false;
		}
	}

	async function handleDelete(item: Installment) {
		if (
			!(await confirmDialog(`确定删除「${item.name}」？`, {
				title: '删除分期记录',
				danger: true,
				confirmText: '删除'
			}))
		)
			return;
		try {
			await installmentApi.remove(item.id);
			hzToast.success('已删除');
			await loadData();
		} catch (e: any) {
			hzToast.error(e.message || '删除失败');
		}
	}
</script>

<svelte:head>
	<title>分期管理 · 货殖</title>
</svelte:head>

<div class="space-y-4">
	<div class="flex items-center justify-between">
		<!-- 列表其实同时包含进行中与已结清（后端按 status 排序），标题此前写死「进行中的分期」并不准确 -->
		<h2 class="text-sm font-medium">
			分期（{list.filter((i) => i.status === 'active').length} 进行中 / {list.length} 总计）
		</h2>
		<Button size="sm" onclick={openNew}>
			<Plus size={16} />
			新增分期
		</Button>
	</div>
	{#if loading}
		<div class="grid gap-3 md:grid-cols-2">
			{#each [1, 2] as i (i)}
				<div class="h-32 animate-pulse rounded-xl bg-muted"></div>
			{/each}
		</div>
	{:else if list.length === 0}
		<Card>
			<div class="py-16 text-center">
				<CreditCard size={32} class="mx-auto mb-3 text-muted-foreground opacity-50" />
				<p class="text-sm text-muted-foreground">暂无分期</p>
			</div>
		</Card>
	{:else}
		<div class="grid gap-3 md:grid-cols-2">
			{#each list as item (item.id)}
				<Card class="group">
					<CardContent class="p-4">
						<div class="mb-2 flex items-center justify-between">
							<div class="truncate font-medium">{item.name}</div>
							<div class="flex items-center gap-1">
								<span class="text-xs text-muted-foreground">
									{item.status === 'active' ? '还款中' : '已结清'}
								</span>
								<button
									class="rounded p-1 opacity-0 transition group-hover:opacity-100 hover:bg-destructive/10"
									onclick={() => handleDelete(item)}
								>
									<Trash2 size={14} class="text-destructive" />
								</button>
							</div>
						</div>
						<!-- total_months 理论上 >=1，但存量脏数据可能为 0，除零会让进度条变成 NaN -->
						<Progress
							value={item.total_months > 0
								? Math.min((item.paid_months / item.total_months) * 100, 100)
								: 0}
						/>
						<div class="mt-2 flex items-center justify-between text-sm">
							<div>
								<span class="font-semibold">{item.paid_months}/{item.total_months}</span>
								<span class="ml-1 text-muted-foreground">期</span>
							</div>
							<div class="font-semibold tabular-nums">
								月供 {formatMoney(item.monthly_amount)}
							</div>
						</div>
						<!-- 分期页此前只显示「已还/总期数 + 月供」，看不到总额、剩余与下次还款日 -->
						<div
							class="mt-2 flex items-center justify-between border-t pt-2 text-xs text-muted-foreground"
						>
							<span>
								剩余 {formatMoney(
									Math.max(0, item.total_amount - item.monthly_amount * item.paid_months)
								)}
								/ {formatMoney(item.total_amount)}
							</span>
							<span>
								{#if item.status === 'active' && item.next_repay_date}
									下次 {formatDate(item.next_repay_date, 'YYYY-MM-DD')}
								{:else}
									已结清
								{/if}
							</span>
						</div>
					</CardContent>
				</Card>
			{/each}
		</div>
	{/if}
</div>

<!-- 新建 Dialog -->
<Dialog bind:open={showDialog}>
	<div class="space-y-4">
		<h3 class="text-lg font-semibold">新增分期</h3>

		<div class="space-y-2">
			<Label>名称</Label>
			<Input bind:value={name} placeholder="例如: 手机分期" />
		</div>

		<div class="grid grid-cols-2 gap-4">
			<div class="space-y-2">
				<Label>总金额</Label>
				<div class="relative">
					<span class="absolute top-1/2 left-3 -translate-y-1/2 text-muted-foreground">¥</span>
					<Input
						class="pl-8"
						type="number"
						step="0.01"
						placeholder="0.00"
						bind:value={totalAmount}
					/>
				</div>
			</div>
			<div class="space-y-2">
				<Label>分期期数</Label>
				<Input type="number" min={1} placeholder="12" bind:value={totalMonths} />
			</div>
		</div>

		<div class="grid grid-cols-2 gap-4">
			<div class="space-y-2">
				<Label>月供金额</Label>
				<div class="relative">
					<span class="absolute top-1/2 left-3 -translate-y-1/2 text-muted-foreground">¥</span>
					<Input
						class="pl-8"
						type="number"
						step="0.01"
						placeholder="自动计算"
						bind:value={monthlyAmount}
					/>
				</div>
			</div>
			<div class="space-y-2">
				<Label>利息总额</Label>
				<div class="relative">
					<span class="absolute top-1/2 left-3 -translate-y-1/2 text-muted-foreground">¥</span>
					<Input
						class="pl-8"
						type="number"
						step="0.01"
						placeholder="0.00"
						bind:value={interestAmount}
					/>
				</div>
			</div>
		</div>

		<div class="grid grid-cols-2 gap-4">
			<div class="space-y-2">
				<Label>分类</Label>
				<select
					class="flex h-9 w-full rounded-md border border-input bg-transparent px-3 py-1 text-sm shadow-sm focus:ring-1 focus:ring-ring focus:outline-none"
					bind:value={categoryId}
				>
					{#each appStore.categories.expense as cat (cat.id)}
						<option value={cat.id}>{cat.icon || '📁'} {cat.name}</option>
					{/each}
				</select>
			</div>
			<div class="space-y-2">
				<Label>账户</Label>
				<AccountSelect bind:value={accountId} includeArchived />
			</div>
		</div>

		<div class="space-y-2">
			<Label>首次还款日</Label>
			<Input type="date" bind:value={firstRepayDate} />
		</div>

		<div class="flex justify-end gap-2 pt-2">
			<Button variant="outline" onclick={() => (showDialog = false)}>取消</Button>
			<Button onclick={handleSave} disabled={saving}>
				{saving ? '保存中...' : '保存'}
			</Button>
		</div>
	</div>
</Dialog>
