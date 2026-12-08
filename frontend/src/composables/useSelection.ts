import { computed, ref } from 'vue'

/**
 * 表格 / 列表多选：单行、整页、Shift 连选，以及全选 / 半选状态。
 *
 * 各处的列表都自己维护一份 key 集合，行为容易长歪（有的能整页选、有的只能逐条点），
 * 统一到这里：调用方只需传入「当前可见顺序的 key 列表」，连选、整页、半选都由这里处理。
 */
export function useSelection() {
  const selected = ref<Set<string>>(new Set())
  // Shift 连选锚点；锚点不在当前页时退化为普通单选，避免跨页误选一大片
  let anchor: string | null = null

  const size = computed(() => selected.value.size)
  const keys = computed(() => [...selected.value])

  function has(key: string): boolean {
    return selected.value.has(key)
  }

  /** 按当前页列表整体判断，用于表头复选框 */
  function allSelected(list: string[]): boolean {
    return list.length > 0 && list.every((key) => selected.value.has(key))
  }

  function someSelected(list: string[]): boolean {
    const hit = list.some((key) => selected.value.has(key))
    return hit && !allSelected(list)
  }

  /**
   * 勾选/取消单行。checked 且带 Shift 时，从锚点到当前行整段选中。
   * list 必须是当前页可见顺序，否则连选会跨页乱选。
   */
  function toggle(key: string, checked: boolean, list: string[] = []) {
    const next = new Set(selected.value)
    const from = anchor ? list.indexOf(anchor) : -1
    const to = list.indexOf(key)
    if (checked && from >= 0 && to >= 0 && from !== to) {
      const [lo, hi] = from < to ? [from, to] : [to, from]
      for (let i = lo; i <= hi; i += 1) next.add(list[i])
    } else if (checked) {
      next.add(key)
    } else {
      next.delete(key)
    }
    selected.value = next
    anchor = key
  }

  /** 勾选/取消整页（或任意给定集合） */
  function setAll(list: string[], checked: boolean) {
    const next = new Set(selected.value)
    for (const key of list) {
      if (checked) next.add(key)
      else next.delete(key)
    }
    selected.value = next
    anchor = null
  }

  /** 批量追加（如「全选所有问题」把跨页结果一次并入） */
  function addMany(items: string[]) {
    const next = new Set(selected.value)
    for (const key of items) next.add(key)
    selected.value = next
    anchor = null
  }

  /** 丢弃已不存在的 key（列表刷新、条目被删后调用） */
  function prune(valid: Iterable<string>) {
    const alive = new Set(valid)
    const next = new Set([...selected.value].filter((key) => alive.has(key)))
    if (next.size !== selected.value.size) selected.value = next
    if (anchor && !alive.has(anchor)) anchor = null
  }

  function clear() {
    selected.value = new Set()
    anchor = null
  }

  return { selected, keys, size, has, allSelected, someSelected, toggle, setAll, addMany, prune, clear }
}
