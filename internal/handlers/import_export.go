package handlers

import (
	"encoding/csv"
	"fmt"
	"huozhi/internal/database"
	"huozhi/internal/dto"
	"huozhi/internal/middleware"
	"huozhi/internal/models"
	"io"
	"log"
	"mime/multipart"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

// ========== 导入导出 ==========

// ExportTransactions 导出CSV
func ExportTransactions(c *gin.Context) {
	uid := middleware.GetUID(c)
	bookID := c.Query("book_id")
	start := c.Query("start_date")
	end := c.Query("end_date")

	// 按 (tx_date, id) 游标分批读取，导出大表时不把全部交易与标签装进内存。
	buildQuery := func() *gorm.DB {
		q := database.DB.Preload("Tags").Where("user_id = ?", uid)
		// book_id=0 表示「全部账本」：与流水/分类/账户列表保持一致，不加账本过滤。
		// 否则传 0 会变成 `book_id = 0` 的字面过滤，导出结果恒为空。
		if bookID != "" && bookID != "0" {
			q = q.Where("book_id = ?", bookID)
		}
		if start != "" {
			q = q.Where("tx_date >= ?", start)
		}
		if end != "" {
			q = q.Where("tx_date < ?", end)
		}
		return q
	}

	// 写入CSV缓存
	c.Writer.Header().Set("Content-Type", "text/csv; charset=utf-8")
	c.Writer.Header().Set("Content-Disposition", "attachment; filename=huozhi_transactions_"+time.Now().Format("20060102")+".csv")
	if _, err := c.Writer.Write([]byte{0xEF, 0xBB, 0xBF}); err != nil { // UTF-8 BOM
		return
	}

	w := csv.NewWriter(c.Writer)
	// csv.Writer 自身记住首个错误，逐条 Write 的返回值由结尾的 Error() 统一收口。
	_ = w.Write([]string{"交易日期", "类型", "分类", "金额", "货币", "账户", "目标账户", "描述", "商家", "标签", "备注", "报销状态"})

	// 映射ID→名称缓存（账户与分类共用同一次全表扫描）
	nameCache := accountNameCache()
	catCache := nameCache
	accCache := nameCache

	const exportBatchSize = 500
	var lastDate time.Time
	var lastID uint
	for first := true; ; first = false {
		q := buildQuery().Order("tx_date ASC, id ASC").Limit(exportBatchSize)
		if !first {
			q = q.Where("(tx_date > ? OR (tx_date = ? AND id > ?))", lastDate, lastDate, lastID)
		}
		var txs []models.Transaction
		if err := q.Find(&txs).Error; err != nil {
			log.Printf("导出 CSV 查询失败: %v", err)
			break
		}
		if len(txs) == 0 {
			break
		}
		for _, t := range txs {
			tagNames := make([]string, 0, len(t.Tags))
			for _, tg := range t.Tags {
				tagNames = append(tagNames, tg.Name)
			}
			toAccStr := ""
			if t.ToAccountID > 0 {
				toAccStr = accCache(t.ToAccountID)
			}
			_ = w.Write([]string{
				t.TxDate.Format("2006-01-02 15:04:05"),
				string(t.Type),
				catCache(t.CategoryID),
				t.Amount.String(),
				t.Currency,
				accCache(t.AccountID),
				toAccStr,
				t.Description,
				t.Merchant,
				strings.Join(tagNames, ";"),
				t.Remark,
				t.ReimburseStatus,
			})
		}
		last := txs[len(txs)-1]
		if len(txs) < exportBatchSize {
			break
		}
		if last.TxDate.Equal(lastDate) && last.ID == lastID {
			// 游标未前进，防止极端情况下死循环
			break
		}
		lastDate, lastID = last.TxDate, last.ID
	}
	w.Flush()
	if err := w.Error(); err != nil {
		// 响应头已经发出去了，只能在服务端留下痕迹
		log.Printf("导出 CSV 中途写入失败: %v", err)
	}
}

// 简单缓存
func accountNameCache() func(uint) string {
	type m struct {
		ID   uint
		Name string
	}
	var accounts []m
	database.DB.Model(&models.Account{}).Select("id, name").Scan(&accounts)
	var cats []m
	database.DB.Model(&models.Category{}).Select("id, name").Scan(&cats)
	cache := make(map[uint]string)
	for _, a := range accounts {
		cache[a.ID] = a.Name
	}
	for _, cc := range cats {
		cache[cc.ID] = cc.Name
	}
	return func(id uint) string {
		if id == 0 {
			return ""
		}
		return cache[id]
	}
}

// ImportTransactions 导入（模板CSV/微信/支付宝 通用简化版）
func ImportTransactions(c *gin.Context) {
	defer invalidateStatisticsCache()
	uid := middleware.GetUID(c)
	var req dto.ImportRequest
	if err := c.ShouldBindQuery(&req); err != nil {
		Bad(c, err.Error())
		return
	}

	file, header, err := c.Request.FormFile("file")
	if err != nil {
		Bad(c, "缺少文件: "+err.Error())
		return
	}
	defer file.Close()

	parser := pickParser(req.Source, header)
	records, err := parser(file, uid, req.BookID)
	if err != nil {
		InternalErr(c, "解析失败: "+err.Error())
		return
	}

	// 入库
	created, skipped := 0, 0
	db := database.DB.Begin()
	var createdTxs []models.Transaction
	for _, rec := range records {
		rec.UserID = uid
		// 保留解析器设置的归属账本（如钱迹导入按「账本」列逐行归属）；
		// 仅当记录自身未指定账本时回退到导入目标账本。
		if rec.BookID == 0 {
			rec.BookID = req.BookID
		}
		if rec.AccountID == 0 || rec.CategoryID == 0 {
			skipped++
			continue
		}
		// 去重检测：
		// - 若解析器已给出外部来源 ID（如钱迹原始交易 ID），按 (user_id, book_id, external_id)
		//   精确去重，保证重复导入同一文件是幂等的；
		// - 否则回退到模糊去重：同一账本、同一天、相同金额、相同类型、相同描述的记录视为重复。
		var exists int64
		if rec.ExternalID != "" {
			db.Model(&models.Transaction{}).Where(
				"user_id = ? AND book_id = ? AND external_id = ?",
				uid, rec.BookID, rec.ExternalID,
			).Count(&exists)
		} else {
			txDay := time.Date(rec.TxDate.Year(), rec.TxDate.Month(), rec.TxDate.Day(), 0, 0, 0, 0, rec.TxDate.Location())
			txNextDay := txDay.AddDate(0, 0, 1)
			db.Model(&models.Transaction{}).Where(
				"user_id = ? AND book_id = ? AND type = ? AND amount = ? AND tx_date >= ? AND tx_date < ? AND description = ?",
				uid, rec.BookID, rec.Type, rec.Amount, txDay, txNextDay, rec.Description,
			).Count(&exists)
		}
		if exists > 0 {
			skipped++
			continue
		}
		tags := rec.Tags
		// 清空，改由下方手动维护 transaction_tags 关联与 count：
		// GORM 的 Create 不会自动累加 Tag.count，且自动关联行为不可靠，与手动记账 CreateTransaction 保持一致。
		rec.Tags = nil
		if err := db.Create(&rec).Error; err == nil {
			created++
			createdTxs = append(createdTxs, rec)
			// 标签关联 + 使用次数累加（与手动记账 CreateTransaction 一致）
			for _, tg := range tags {
				db.Create(&models.TransactionTag{TransactionID: rec.ID, TagID: tg.ID})
				db.Model(&models.Tag{}).Where("id = ?", tg.ID).UpdateColumn("count", gorm.Expr("count + 1"))
			}
			// 更新余额
			var from, to models.Account
			db.First(&from, rec.AccountID)
			if rec.ToAccountID > 0 {
				db.First(&to, rec.ToAccountID)
			}
			updateAccountBalances(db, &rec, &from, &to, true)
		} else {
			skipped++
		}
	}

	// 解析钱迹「关联账单」：将本批次已创建交易的 RefundOfExternalID 解析为 RefundOfID 外键
	resolveRefundLinks(db, uid, createdTxs)

	db.Commit()

	OK(c, gin.H{
		"created": created,
		"skipped": skipped,
		"total":   len(records),
		"source":  req.Source,
	})
}

// pickParser 选择解析器
func pickParser(source string, header *multipart.FileHeader) func(io.Reader, uint, uint) ([]models.Transaction, error) {
	switch source {
	case "wechat":
		return parseWeChat
	case "alipay":
		return parseAlipay
	case "qianji":
		return parseQianJi
	case "template":
		fallthrough
	default:
		// 钱迹导出为 xlsx，按扩展名自动识别
		if header != nil && isXLSX(header.Filename) {
			return parseQianJi
		}
		return parseTemplateCSV
	}
}

// parseTemplateCSV 解析模板CSV
func parseTemplateCSV(f io.Reader, uid, bookID uint) ([]models.Transaction, error) {
	reader := csv.NewReader(f)
	reader.FieldsPerRecord = -1
	records, err := reader.ReadAll()
	if err != nil {
		return nil, err
	}
	if len(records) < 2 {
		return nil, fmt.Errorf("空文件")
	}

	// 默认分类/账户映射
	expenseCat := findCategoryOrCreate(uid, bookID, "其他支出", models.KindExpense, "📦")
	incomeCat := findCategoryOrCreate(uid, bookID, "其他收入", models.KindIncome, "💰")
	acc := findAccountOrFirst(uid, bookID)

	var out []models.Transaction
	for i := 1; i < len(records); i++ {
		row := records[i]
		if len(row) < 4 {
			continue
		}
		dateStr := row[0]
		ttype := strings.ToLower(strings.TrimSpace(row[1]))
		amountStr := strings.TrimSpace(row[2])
		catName := strings.TrimSpace(row[3])
		desc := ""
		if len(row) > 4 {
			desc = row[4]
		}
		amt, _ := strconv.ParseFloat(amountStr, 64)
		if amt <= 0 {
			continue
		}
		d, e := time.Parse("2006-01-02", dateStr)
		if e != nil {
			d, _ = time.Parse("2006/1/2", dateStr)
		}
		if d.IsZero() {
			d = time.Now()
		}

		tx := models.Transaction{
			Amount:      models.FromYuan(amt),
			Currency:    "CNY",
			AccountID:   acc.ID,
			TxDate:      d,
			Description: desc,
		}
		switch ttype {
		case "expense", "支出", "outcome":
			tx.Type = models.TxExpense
			tx.CategoryID = matchCategory(uid, bookID, catName, models.KindExpense, expenseCat)
		case "income", "收入":
			tx.Type = models.TxIncome
			tx.CategoryID = matchCategory(uid, bookID, catName, models.KindIncome, incomeCat)
		default:
			if amt > 0 {
				tx.Type = models.TxExpense
				tx.CategoryID = expenseCat.ID
			}
		}
		tx.IncludeInBalance = true
		tx.IncludeInBudget = true
		out = append(out, tx)
	}
	return out, nil
}

// parseWeChat 简化版微信账单解析（正式版需处理微信开头20多行说明）
func parseWeChat(f io.Reader, uid, bookID uint) ([]models.Transaction, error) {
	reader := csv.NewReader(f)
	reader.FieldsPerRecord = -1
	all, _ := reader.ReadAll()
	expenseCat := findCategoryOrCreate(uid, bookID, "其他支出", models.KindExpense, "📦")
	incomeCat := findCategoryOrCreate(uid, bookID, "其他收入", models.KindIncome, "💰")
	acc := findAccountOrFirst(uid, bookID)

	var out []models.Transaction
	started := false
	for _, row := range all {
		if len(row) == 0 {
			continue
		}
		first := strings.TrimSpace(row[0])
		if first == "交易时间" || strings.HasPrefix(first, "交易时间") {
			started = true
			continue
		}
		if !started || len(row) < 5 {
			continue
		}
		// 微信列：交易时间,交易类型,交易对方,商品,收/支,金额(元),支付方式,当前状态,交易单号,商户单号,备注
		dateStr := row[0]
		ioType := strings.TrimSpace(row[4])
		amountStr := strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(row[5]), "¥"), "￥")
		desc := strings.TrimSpace(row[3])
		merchant := strings.TrimSpace(row[2])
		amt, _ := strconv.ParseFloat(amountStr, 64)
		if amt <= 0 {
			continue
		}
		d, _ := time.Parse("2006-01-02 15:04:05", dateStr)
		if d.IsZero() {
			continue
		}
		tx := models.Transaction{
			Amount:      models.FromYuan(amt),
			Currency:    "CNY",
			AccountID:   acc.ID,
			TxDate:      d,
			Description: desc,
			Merchant:    merchant,
		}
		switch ioType {
		case "支出":
			tx.Type = models.TxExpense
			tx.CategoryID = expenseCat.ID
		case "收入":
			tx.Type = models.TxIncome
			tx.CategoryID = incomeCat.ID
		default:
			continue
		}
		tx.IncludeInBalance = true
		tx.IncludeInBudget = true
		out = append(out, tx)
	}
	return out, nil
}

// parseAlipay 简化版支付宝账单解析
func parseAlipay(f io.Reader, uid, bookID uint) ([]models.Transaction, error) {
	reader := csv.NewReader(f)
	reader.FieldsPerRecord = -1
	all, _ := reader.ReadAll()
	expenseCat := findCategoryOrCreate(uid, bookID, "其他支出", models.KindExpense, "📦")
	incomeCat := findCategoryOrCreate(uid, bookID, "其他收入", models.KindIncome, "💰")
	acc := findAccountOrFirst(uid, bookID)

	var out []models.Transaction
	started := false
	for _, row := range all {
		if len(row) == 0 {
			continue
		}
		first := strings.TrimSpace(row[0])
		if first == "交易时间" || first == "交易创建时间" {
			started = true
			continue
		}
		if !started || len(row) < 6 {
			continue
		}
		// 支付宝列大致：交易创建时间,付款时间,最近修改时间,交易来源地,类型,交易对方,商品名称,金额（元）,收/支,交易状态,服务费,成功退款,备注,资金状态
		dateStr := strings.TrimSpace(row[0])
		if strings.TrimSpace(row[1]) != "" {
			dateStr = strings.TrimSpace(row[1])
		}
		ioType := strings.TrimSpace(row[8])
		amountStr := strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(row[7]), "¥"), "￥")
		amountStr = strings.ReplaceAll(amountStr, ",", "")
		desc := strings.TrimSpace(row[6])
		merchant := strings.TrimSpace(row[5])
		status := strings.TrimSpace(row[9])
		if status != "交易成功" && status != "支付成功" {
			continue
		}
		amt, _ := strconv.ParseFloat(amountStr, 64)
		if amt <= 0 {
			continue
		}
		d, _ := time.Parse("2006-01-02 15:04:05", dateStr)
		if d.IsZero() {
			continue
		}
		tx := models.Transaction{
			Amount:      models.FromYuan(amt),
			Currency:    "CNY",
			AccountID:   acc.ID,
			TxDate:      d,
			Description: desc,
			Merchant:    merchant,
		}
		switch ioType {
		case "支出":
			tx.Type = models.TxExpense
			tx.CategoryID = expenseCat.ID
		case "收入":
			tx.Type = models.TxIncome
			tx.CategoryID = incomeCat.ID
		default:
			continue
		}
		tx.IncludeInBalance = true
		tx.IncludeInBudget = true
		out = append(out, tx)
	}
	return out, nil
}

// ========== 辅助工具 ==========
func findCategoryOrCreate(uid, bookID uint, name string, kind models.CategoryKind, icon string) models.Category {
	var c models.Category
	err := database.DB.Where("user_id = ? AND (book_id = 0 OR book_id = ?) AND name = ? AND kind = ?", uid, bookID, name, kind).First(&c).Error
	if err == nil {
		return c
	}
	c = models.Category{
		UserID: uid, BookID: bookID, Name: name, Kind: kind, Icon: icon,
	}
	database.DB.Create(&c)
	return c
}

// matchCategory 按名称匹配「一级分类」（parent_id=0，限定 kind），模板 CSV / 微信 / 支付宝解析用。
// 限定顶层避免命中二级分类导致层级错乱；不存在时回退 fallback。
func matchCategory(uid, bookID uint, name string, kind models.CategoryKind, fallback models.Category) uint {
	if name == "" {
		return fallback.ID
	}
	var c models.Category
	err := database.DB.Where("user_id = ? AND (book_id = 0 OR book_id = ?) AND parent_id = 0 AND name = ? AND kind = ?", uid, bookID, name, kind).First(&c).Error
	if err == nil {
		return c.ID
	}
	// 模糊
	err = database.DB.Where("user_id = ? AND (book_id = 0 OR book_id = ?) AND parent_id = 0 AND kind = ? AND name LIKE ?",
		uid, bookID, kind, "%"+name+"%").First(&c).Error
	if err == nil {
		return c.ID
	}
	return fallback.ID
}

func findAccountOrFirst(uid, bookID uint) models.Account {
	var c models.Account
	err := database.DB.Where("user_id = ? AND (book_id = 0 OR book_id = ?)", uid, bookID).
		Order("id ASC").First(&c).Error
	if err != nil {
		// 创建一个默认账户
		c = models.Account{
			UserID: uid, BookID: bookID, Name: "导入账户",
			Type: models.AccCash, Currency: "CNY", Icon: "📦",
		}
		database.DB.Create(&c)
	}
	return c
}

// DownloadImportTemplate 下载CSV模板
func DownloadImportTemplate(c *gin.Context) {
	c.Writer.Header().Set("Content-Type", "text/csv; charset=utf-8")
	c.Writer.Header().Set("Content-Disposition", "attachment; filename=huozhi_template.csv")
	_, _ = c.Writer.Write([]byte{0xEF, 0xBB, 0xBF}) // UTF-8 BOM
	w := csv.NewWriter(c.Writer)
	_ = w.Write([]string{"交易日期", "类型(expense/income)", "金额", "分类名称", "描述/备注"})
	now := time.Now()
	_ = w.Write([]string{now.Format("2006-01-02"), "expense", "35.50", "餐饮", "午餐：黄焖鸡米饭"})
	_ = w.Write([]string{now.Format("2006-01-02"), "income", "8000.00", "工资", "8月工资"})
	w.Flush()
	if err := w.Error(); err != nil {
		log.Printf("导出 CSV 模板失败: %v", err)
	}
}

// GetBill 获取月度账单完整数据（前端可渲染 + window.print() 导出 PDF）
// Query: month=2026-09, book_id=2
func GetBill(c *gin.Context) {
	uid := middleware.GetUID(c)
	monthStr := c.Query("month")
	if monthStr == "" {
		monthStr = time.Now().Format("2006-01")
	}
	bookIDStr := c.Query("book_id")

	// 解析月份
	loc := time.Now().Location()
	parsed, err := time.Parse("2006-01", monthStr)
	if err != nil {
		Bad(c, "月份格式错误，应为 YYYY-MM")
		return
	}
	first := time.Date(parsed.Year(), parsed.Month(), 1, 0, 0, 0, 0, loc)
	last := first.AddDate(0, 1, -1)

	// 与 GetStatistics 相同：GORM 复用同一查询对象会累积 Where 条件，
	// 每次汇总都从干净的 base 查询开始。
	base := func() *gorm.DB {
		q := database.DB.Where("user_id = ?", uid)
		if bookIDStr != "" && bookIDStr != "0" {
			var bid uint
			_, _ = fmt.Sscanf(bookIDStr, "%d", &bid)
			if bid > 0 {
				q = q.Where("book_id = ?", bid)
			}
		}
		return q
	}

	// === 收支汇总 ===
	var income, expense models.Money
	var incomeCnt, expenseCnt int64
	var incSum, expSum float64
	base().Model(&models.Transaction{}).
		Where("tx_date >= ? AND tx_date < ? AND type IN ? AND include_in_balance = ?",
			first, last.AddDate(0, 0, 1), []string{string(models.TxIncome), string(models.TxRefund)}, true).
		Select("COALESCE(SUM(amount), 0), COUNT(*)").Row().Scan(&incSum, &incomeCnt)
	base().Model(&models.Transaction{}).
		Where("tx_date >= ? AND tx_date < ? AND type = ? AND include_in_balance = ?",
			first, last.AddDate(0, 0, 1), string(models.TxExpense), true).
		Select("COALESCE(SUM(amount), 0), COUNT(*)").Row().Scan(&expSum, &expenseCnt)
	income = models.FromCents(incSum)
	expense = models.FromCents(expSum)

	// === 分类汇总 ===
	var catRows []struct {
		CategoryID uint
		Kind       string
		SumAmount  float64
		Count      int64
	}
	base().Model(&models.Transaction{}).
		Where("tx_date >= ? AND tx_date < ? AND type IN ?",
			first, last.AddDate(0, 0, 1), []string{string(models.TxExpense), string(models.TxIncome), string(models.TxRefund)}).
		Select("category_id, type, SUM(amount) sum_amount, COUNT(*) count").
		Group("category_id, type").Scan(&catRows)

	catMap := make(map[uint]map[string]models.Money)
	catCntMap := make(map[uint]int64)
	for _, r := range catRows {
		if _, ok := catMap[r.CategoryID]; !ok {
			catMap[r.CategoryID] = map[string]models.Money{"expense": 0, "income": 0}
		}
		switch r.Kind {
		case string(models.TxExpense):
			catMap[r.CategoryID]["expense"] += models.FromCents(r.SumAmount)
		default:
			catMap[r.CategoryID]["income"] += models.FromCents(r.SumAmount)
		}
		catCntMap[r.CategoryID] += r.Count
	}

	var cats []models.Category
	database.DB.Where("id IN ?", mapKeys(catMap)).Find(&cats)
	catInfo := make(map[uint]models.Category)
	for _, c := range cats {
		catInfo[c.ID] = c
	}

	// 复用 statistics.go 中的统一排行条目类型（含可排序的 Amount 字段）
	var expRank, incRank []categoryRankItem
	for id, m := range catMap {
		info := catInfo[id]
		if m["expense"] > 0 {
			pct := 0.0
			if expense > 0 {
				pct = round2(m["expense"].Yuan() / expense.Yuan() * 100)
			}
			expRank = append(expRank, categoryRankItem{
				ID: id, Name: info.Name, Icon: info.Icon, Color: info.Color,
				Amount: m["expense"], Count: catCntMap[id], Percent: pct, Kind: "expense",
			})
		}
		if m["income"] > 0 {
			pct := 0.0
			if income > 0 {
				pct = round2(m["income"].Yuan() / income.Yuan() * 100)
			}
			incRank = append(incRank, categoryRankItem{
				ID: id, Name: info.Name, Icon: info.Icon, Color: info.Color,
				Amount: m["income"], Count: catCntMap[id], Percent: pct, Kind: "income",
			})
		}
	}
	sortByAmountDesc(expRank)
	sortByAmountDesc(incRank)

	// === 每日趋势 ===
	type trendPoint struct {
		Date    string       `json:"date"`
		Income  models.Money `json:"income"`
		Expense models.Money `json:"expense"`
		Net     models.Money `json:"net"`
	}
	var days []trendPoint
	for d := first; !d.After(last); d = d.AddDate(0, 0, 1) {
		var inc, exp float64
		base().Model(&models.Transaction{}).
			Where("tx_date >= ? AND tx_date < ? AND type IN ? AND include_in_balance = ?",
				d, d.AddDate(0, 0, 1), []string{string(models.TxIncome), string(models.TxRefund)}, true).
			Select("COALESCE(SUM(amount), 0)").Row().Scan(&inc)
		base().Model(&models.Transaction{}).
			Where("tx_date >= ? AND tx_date < ? AND type = ? AND include_in_balance = ?",
				d, d.AddDate(0, 0, 1), string(models.TxExpense), true).
			Select("COALESCE(SUM(amount), 0)").Row().Scan(&exp)
		dayIncome, dayExpense := models.FromCents(inc), models.FromCents(exp)
		days = append(days, trendPoint{
			Date:    d.Format("01-02"),
			Income:  dayIncome,
			Expense: dayExpense,
			Net:     dayIncome - dayExpense,
		})
	}

	// === 预算执行 ===
	var budgets []models.Budget
	database.DB.Where("user_id = ? AND start_date <= ? AND end_date >= ?", uid, last, first).Find(&budgets)
	type budgOut struct {
		ID           uint         `json:"id"`
		Name         string       `json:"name"`
		Amount       models.Money `json:"amount"`
		UsedAmount   models.Money `json:"used_amount"`
		Remaining    models.Money `json:"remaining"`
		UsageRate    float64      `json:"usage_rate"`
		IsOverBudget bool         `json:"is_over_budget"`
		CategoryID   uint         `json:"category_id"`
		CategoryName string       `json:"category_name"`
	}
	var budgOuts []budgOut
	for _, b := range budgets {
		name := "总预算"
		if b.CategoryID > 0 {
			if c, ok := catInfo[b.CategoryID]; ok {
				name = c.Name
			}
		}
		rate := 0.0
		if b.Amount > 0 {
			rate = round2(b.UsedAmount.Yuan() / b.Amount.Yuan() * 100)
		}
		budgOuts = append(budgOuts, budgOut{
			ID: b.ID, Amount: b.Amount, UsedAmount: b.UsedAmount,
			Remaining: b.Amount - b.UsedAmount, UsageRate: rate,
			IsOverBudget: b.UsedAmount > b.Amount, CategoryID: b.CategoryID,
			Name: name, CategoryName: name,
		})
	}

	// === 账户资产快照 ===
	var accounts []models.Account
	database.DB.Where("user_id = ? AND is_archived = ?", uid, false).Find(&accounts)
	var totalAsset, totalDebt models.Money
	for _, a := range accounts {
		if !a.IncludeInTotal {
			continue
		}
		switch a.Type {
		case models.AccLiability, models.AccCredit:
			totalDebt += a.Balance
		default:
			totalAsset += a.Balance
		}
	}

	// === 书籍信息 ===
	var bookName string
	if bookIDStr != "" && bookIDStr != "0" {
		var b models.Book
		database.DB.Where("id = ? AND user_id = ?", mustUint(bookIDStr), uid).First(&b)
		bookName = b.Name
	}

	// === 用户信息 ===
	var user models.User
	database.DB.First(&user, uid)

	OK(c, gin.H{
		"meta": gin.H{
			"month":        monthStr,
			"range_start":  first.Format("2006-01-02"),
			"range_end":    last.Format("2006-01-02"),
			"book_name":    bookName,
			"user_name":    user.Nickname,
			"generated_at": time.Now().Format("2006-01-02 15:04:05"),
		},
		"summary": gin.H{
			"total_income":      income,
			"total_expense":     expense,
			"net":               income - expense,
			"income_count":      incomeCnt,
			"expense_count":     expenseCnt,
			"transaction_count": incomeCnt + expenseCnt,
			"avg_daily_expense": round2(expense.Yuan() / float64(last.Day())),
		},
		"category_expense": expRank,
		"category_income":  incRank,
		"daily_trend":      days,
		"budgets":          budgOuts,
		"assets": gin.H{
			"total_asset": totalAsset,
			"total_debt":  totalDebt,
			"net_asset":   totalAsset - totalDebt,
		},
	})
}

// resolveRefundLinks 将钱迹「关联账单」(RefundOfExternalID) 解析为 RefundOfID 外键。
// 优先在本批次已创建交易的内存映射中查找，其次回退到库内已存在交易（支持跨导入/历史数据关联）。
func resolveRefundLinks(db *gorm.DB, uid uint, createdTxs []models.Transaction) {
	if len(createdTxs) == 0 {
		return
	}
	// 内存映射：本批次外部 ID -> 内部自增 ID
	mem := make(map[string]uint, len(createdTxs))
	for _, ct := range createdTxs {
		if ct.ExternalID != "" {
			mem[ct.ExternalID] = ct.ID
		}
	}
	resolve := func(ext string) uint {
		if id, ok := mem[ext]; ok {
			return id
		}
		var t models.Transaction
		if db.Where("user_id = ? AND external_id = ?", uid, ext).First(&t).Error == nil {
			return t.ID
		}
		return 0
	}
	for _, ct := range createdTxs {
		if ct.RefundOfExternalID == "" {
			continue
		}
		if rid := resolve(ct.RefundOfExternalID); rid != 0 && rid != ct.ID {
			db.Model(&models.Transaction{}).Where("id = ?", ct.ID).Update("refund_of_id", rid)
		}
	}
}

func mapKeys(m map[uint]map[string]models.Money) []uint {
	out := make([]uint, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

func mustUint(s string) uint {
	var n uint
	_, _ = fmt.Sscanf(s, "%d", &n)
	return n
}
