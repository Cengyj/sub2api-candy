export default {
  candyCheck: {
    passed: '通过',
    notPassed: '未通过',
    inconclusive: '无法判定',
    suspended: '已暂停调度',
    moved: '已移组',
    movedTo: '已移至组 #{id}',
    needsReview: '待人工核对'
  },
  candyTrend: {
    title: '糖果检测',
    empty: '暂无检测结果',
    unavailable: '当前账号不支持糖果检测',
    failed: '暂无可用的检测数据',
    score: '最近 {count} 轮，答对 {correct} / {scored}，正确率 {rate}，右侧为最新结果',
    unscored: '最近 {count} 轮暂无有效分数，右侧为最新结果',
    selected: '为所选 {count} 个账号新建巡检',
    tooMany: '每条巡检策略最多选择 100 个账号，请缩小选择范围。',
    syncingAccount: '正在核对账号的调度和分组状态。如未恢复，请刷新账号列表。'
  }
}
