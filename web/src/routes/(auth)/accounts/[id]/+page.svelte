<script lang="ts">
	import { confirmDialog } from '#lib/components/ui/confirm-store.svelte';
	import { page } from '$app/state';
	import { goto } from '$app/navigation';
	import { onMount } from 'svelte';
	import Button from '#lib/components/ui/Button.svelte';
	import Input from '#lib/components/ui/Input.svelte';
	import Label from '#lib/components/ui/Label.svelte';
	import Card from '#lib/components/ui/Card.svelte';
	import CardContent from '#lib/components/ui/CardContent.svelte';
	import CardHeader from '#lib/components/ui/CardHeader.svelte';
	import CardTitle from '#lib/components/ui/CardTitle.svelte';
	import { accountApi } from '#lib/api/modules/accounts';
	import { appStore } from '#lib/stores/app';
	import { hzToast } from '#lib/components/ui/toast';
	import { detectBankName, detectAccountType } from '#lib/utils/bank-themes';
	import IconPicker from '#lib/components/IconPicker.svelte';
	import type { Account, AccountType } from '#lib/types';
	import { Save, X, Archive } from '@lucide/svelte';
	import { resolve } from '$app/paths';

	let accountId = $derived(Number((page?.params as any)?.id));
	let account = $state<Account | null>(null);
	let loading = $state(true);
	let saving = $state(false);

	let name = $state('');
	let type = $state<AccountType>('bank');
	let typeTouched = $state(false);
	let balance = $state('');
	let initialAmount = $state('');
	let bankName = $state('');
	let bankNameTouched = $state(false);
	let icon = $state('');
	let fullCardNo = $state('');
	// C15：完整卡号需二次验证后按需显示
	let cardLoaded = $state(false);
	let revealing = $state(false);
	let creditLimit = $state('');
	let billDay = $state('');
	let repayDay = $state('');
	let includeInTotal = $state(true);
	let includeInBudget = $state(false);
	let remark = $state('');

	const accountTypes: { value: AccountType; label: string }[] = [
		{ value: 'cash', label: '现金' },
		{ value: 'bank', label: '银行卡' },
		{ value: 'credit', label: '信用卡' },
		{ value: 'prepaid', label: '预付卡' },
		{ value: 'investment', label: '投资' },
		{ value: 'liability', label: '负债' },
		{ value: 'virtual', label: '虚拟账户' }
	];

	const isCredit = $derived(type === 'credit');

	onMount(async () => {
		try {
			account = await accountApi.get(accountId);
			name = account.name;
			type = account.type;
			balance = String(account.balance);
			initialAmount = String(account.initial_amount);
			bankName = account.bank_name || '';
			icon = (account as any).icon || '';
			creditLimit = account.credit_limit ? String(account.credit_limit) : '';
			billDay = account.bill_day ? String(account.bill_day) : '';
			repayDay = account.repay_day ? String(account.repay_day) : '';
			includeInTotal = account.include_in_total;
			includeInBudget = account.include_in_budget;
			remark = account.remark || '';
			// C15：不再自动拉取完整卡号。解密前必须重新输入登录密码，
			// 由 revealFullCardNo() 按需触发。
		} catch {
			hzToast.error('加载账户失败');
			goto(resolve('/(auth)/accounts'));
		} finally {
			loading = false;
		}
	});

	// C15：二次验证后解密完整卡号
	async function revealFullCardNo() {
		const pwd = window.prompt('出于安全考虑，请重新输入登录密码以查看完整卡号：');
		if (!pwd) return;
		revealing = true;
		try {
			const fc: any = await accountApi.getFullCardNo(accountId, pwd);
			fullCardNo = fc.full_card_no || '';
			cardLoaded = true;
			hzToast.success('已显示完整卡号');
		} catch (e: any) {
			hzToast.error(e.message || '密码错误或该账户未保存完整卡号');
		} finally {
			revealing = false;
		}
	}

	function onNameInput() {
		if (!bankNameTouched) {
			const bn = detectBankName(name);
			if (bn) bankName = bn;
		}
		if (!typeTouched) {
			const t = detectAccountType(name);
			if (t === 'virtual' || t === 'credit') type = t;
		}
	}

	async function handleSave() {
		if (!name.trim()) {
			hzToast.warning('请输入账户名称');
			return;
		}

		saving = true;
		try {
			// 基于已加载的完整账户对象覆盖，避免更新接口把未编辑的字段（图标/颜色/分组等）清空
			const data: any = { ...(account || {}) };
			data.name = name.trim();
			data.type = type;
			data.balance = parseFloat(balance) || 0;
			data.initial_amount = parseFloat(initialAmount) || 0;
			data.include_in_total = includeInTotal;
			data.include_in_budget = includeInBudget;
			data.icon = icon;
			if (bankName.trim()) data.bank_name = bankName.trim();
			if (fullCardNo.trim()) data.full_card_no = fullCardNo.replace(/\s/g, '');
			if (isCredit && creditLimit) data.credit_limit = parseFloat(creditLimit);
			if (isCredit && billDay) data.bill_day = parseInt(billDay);
			if (isCredit && repayDay) data.repay_day = parseInt(repayDay);
			if (remark.trim()) data.remark = remark.trim();

			await accountApi.update(accountId, data);
			hzToast.success('账户更新成功');
			await appStore.loadDictionaries();
			goto(resolve('/(auth)/accounts'));
		} catch (e: any) {
			hzToast.error(e.message || '更新失败');
		} finally {
			saving = false;
		}
	}

	async function handleArchive() {
		if (
			!(await confirmDialog(
				'归档后该账户将不再出现在「添加账单」的账户选择中，可随时在账户列表恢复。确定归档？',
				{ title: '归档账户', confirmText: '归档' }
			))
		)
			return;

		try {
			await accountApi.remove(accountId);
			hzToast.success('账户已归档');
			await appStore.loadDictionaries();
			goto(resolve('/(auth)/accounts'));
		} catch (e: any) {
			hzToast.error(e.message || '归档失败');
		}
	}
</script>

<svelte:head>
	<title>编辑账户 · 货殖</title>
</svelte:head>

<div class="mx-auto max-w-xl">
	{#if loading}
		<div class="animate-pulse py-16 text-center text-sm text-muted-foreground">加载中...</div>
	{:else}
		<Card>
			<CardHeader>
				<CardTitle>编辑账户</CardTitle>
			</CardHeader>
			<CardContent class="space-y-5">
				<!-- 账户名称 -->
				<div class="space-y-2">
					<Label>账户名称</Label>
					<Input
						placeholder="例如: 招商银行信用卡、微信钱包"
						bind:value={name}
						oninput={onNameInput}
					/>
					<p class="text-xs text-muted-foreground">
						输入名称后会自动识别银行/机构（如「招商银行信用卡」→ 招商银行）
					</p>
				</div>

				<!-- 图标 -->
				<div class="space-y-2">
					<Label>图标</Label>
					<IconPicker bind:value={icon} {bankName} {name} {type} />
				</div>

				<!-- 账户类型 -->
				<div class="space-y-2">
					<Label>账户类型</Label>
					<select
						class="flex h-9 w-full rounded-md border border-input bg-transparent px-3 py-1 text-sm shadow-sm focus:ring-1 focus:ring-ring focus:outline-none"
						bind:value={type}
						onchange={() => (typeTouched = true)}
					>
						{#each accountTypes as t (t.value)}
							<option value={t.value}>{t.label}</option>
						{/each}
					</select>
				</div>

				<!-- 余额 -->
				<div class="space-y-2">
					<Label>当前余额</Label>
					<div class="relative">
						<span class="absolute top-1/2 left-3 -translate-y-1/2 text-muted-foreground">¥</span>
						<Input class="pl-8" type="number" step="0.01" placeholder="0.00" bind:value={balance} />
					</div>
				</div>

				<!-- 初始金额 -->
				<div class="space-y-2">
					<Label>初始金额（用于统计）</Label>
					<div class="relative">
						<span class="absolute top-1/2 left-3 -translate-y-1/2 text-muted-foreground">¥</span>
						<Input
							class="pl-8"
							type="number"
							step="0.01"
							placeholder="0.00"
							bind:value={initialAmount}
						/>
					</div>
				</div>

				<!-- 银行名称 -->
				<div class="space-y-2">
					<Label>银行/机构名称</Label>
					<Input
						placeholder="例如: 工商银行、支付宝"
						bind:value={bankName}
						oninput={() => (bankNameTouched = true)}
					/>
				</div>

				<!-- 银行卡号 -->
				<div class="space-y-2">
					<Label>银行卡号</Label>
					<Input
						placeholder="选填，仅本地展示末四位，完整卡号加密存储"
						inputmode="numeric"
						maxlength={23}
						bind:value={fullCardNo}
					/>
					<!-- C15：完整卡号不再随页面加载自动拉取，改为按需 + 二次验证 -->
					<div class="flex items-center justify-between">
						<p class="text-[11px] text-muted-foreground">
							{#if cardLoaded}已解密显示，编辑后保存即覆盖{:else}留空则保持原卡号不变{/if}
						</p>
						<button
							type="button"
							class="text-[11px] text-primary hover:underline"
							onclick={revealFullCardNo}
							disabled={revealing}
						>
							{revealing ? '验证中…' : cardLoaded ? '重新获取' : '查看完整卡号'}
						</button>
					</div>
				</div>

				<!-- 信用卡专属字段 -->
				{#if isCredit}
					<div class="space-y-4 rounded-lg border border-dashed p-4">
						<p class="text-sm font-medium text-muted-foreground">信用卡信息</p>

						<div class="space-y-2">
							<Label>信用额度</Label>
							<div class="relative">
								<span class="absolute top-1/2 left-3 -translate-y-1/2 text-muted-foreground">
									¥
								</span>
								<Input
									class="pl-8"
									type="number"
									step="0.01"
									placeholder="0.00"
									bind:value={creditLimit}
								/>
							</div>
						</div>

						<div class="grid grid-cols-2 gap-4">
							<div class="space-y-2">
								<Label>账单日</Label>
								<Input type="number" min={1} max={31} placeholder="1-31" bind:value={billDay} />
							</div>
							<div class="space-y-2">
								<Label>还款日</Label>
								<Input type="number" min={1} max={31} placeholder="1-31" bind:value={repayDay} />
							</div>
						</div>
					</div>
				{/if}

				<!-- 开关选项 -->
				<div class="space-y-3">
					<label class="flex cursor-pointer items-center gap-3">
						<input type="checkbox" bind:checked={includeInTotal} class="rounded border-input" />
						<span class="text-sm">纳入总资产统计</span>
					</label>
					<label class="flex cursor-pointer items-center gap-3">
						<input type="checkbox" bind:checked={includeInBudget} class="rounded border-input" />
						<span class="text-sm">纳入预算统计</span>
					</label>
				</div>

				<!-- 备注 -->
				<div class="space-y-2">
					<Label>备注</Label>
					<Input placeholder="可选" bind:value={remark} />
				</div>

				<!-- 按钮 -->
				<div class="flex gap-2 pt-2">
					<Button class="flex-1" onclick={handleSave} disabled={saving}>
						<Save size={16} />
						{saving ? '保存中...' : '保存'}
					</Button>
					<Button variant="outline" onclick={() => goto(resolve('/(auth)/accounts'))}>
						<X size={16} />
						取消
					</Button>
				</div>
			</CardContent>
		</Card>

		<!-- 删除按钮 -->
		<div class="mt-4">
			<Button variant="destructive" class="w-full" onclick={handleArchive}>
				<Archive size={16} />
				归档账户
			</Button>
		</div>
	{/if}
</div>
