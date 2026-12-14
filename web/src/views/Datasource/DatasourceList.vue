<!--
  数据源列表页面组件
  功能：展示所有数据源（MySQL/PostgreSQL/SQLite/Redis/rqlite/Doris/StarRocks/Kafka/Prometheus），
       支持搜索/类型筛选/编辑/测试连接/权限管理/连接池监控/删除
  主要区域：工具栏、数据源分页表格、连接池监控弹窗（含 SVG 仪表盘）
-->
<template>
  <div class="datasource-list-page">
    <div class="page-toolbar">
      <div class="toolbar-left">
        <el-input
          v-model="searchQuery"
          placeholder="搜索数据源..."
          :prefix-icon="Search"
          class="search-input"
          clearable
        />
        <el-select v-model="filterType" placeholder="类型" clearable class="filter-select">
          <el-option
            v-for="(label, key) in dsTypeLabels"
            :key="key"
            :label="label"
            :value="key"
          />
        </el-select>
      </div>
      <div class="toolbar-right">
        <el-button :icon="Refresh" @click="loadDatasources" :loading="loading" class="refresh-btn">刷新</el-button>
        <el-button v-if="canCreate" :icon="Plus" @click="handleCreate" class="create-btn">新建数据源</el-button>
      </div>
    </div>

    <div class="table-wrapper">
      <el-table :data="datasources" v-loading="loading" stripe height="100%">
        <el-table-column prop="id" label="ID" width="70" />
        <el-table-column prop="name" label="名称" :min-width="150" show-overflow-tooltip>
          <template #default="{ row }">
            {{ row.name }}
            <el-tag v-if="row.cross_domain" size="small" type="warning" effect="plain">跨领域</el-tag>
          </template>
        </el-table-column>
        <el-table-column prop="type" label="类型" width="130" align="center">
          <template #default="{ row }">
            <el-tag effect="light">{{ dsTypeLabels[row.type] || row.type }}</el-tag>
          </template>
        </el-table-column>
        <el-table-column label="主机" :min-width="150" show-overflow-tooltip>
          <template #default="{ row }">
            {{ getHostDisplay(row) }}
          </template>
        </el-table-column>
        <el-table-column prop="port" label="端口" width="90" align="center">
          <template #default="{ row }">
            {{ row.port || '-' }}
          </template>
        </el-table-column>
        <el-table-column prop="test_status" label="连接状态" width="120" align="center">
          <template #default="{ row }">
            <el-tag
              :type="getTestStatusType(row.test_status)"
              effect="light"
              size="small"
            >
              {{ getTestStatusLabel(row.test_status) }}
            </el-tag>
          </template>
        </el-table-column>
        <el-table-column prop="is_enabled" label="状态" width="90" align="center">
          <template #default="{ row }">
            <el-tag :type="row.is_enabled ? 'success' : 'info'" effect="light" size="small">
              {{ row.is_enabled ? '启用' : '禁用' }}
            </el-tag>
          </template>
        </el-table-column>
        <el-table-column prop="domain_name" label="所属领域" width="130" show-overflow-tooltip>
          <template #default="{ row }">
            {{ row.domain_name || '-' }}
          </template>
        </el-table-column>
        <el-table-column prop="created_by_name" label="创建者" width="100" show-overflow-tooltip>
          <template #default="{ row }">
            {{ row.created_by_name || '-' }}
          </template>
        </el-table-column>
        <el-table-column prop="allow_write_sql" label="DML" width="90" align="center">
          <template #default="{ row }">
            <el-tag :type="row.allow_write_sql ? 'warning' : 'info'" effect="light" size="small">
              {{ row.allow_write_sql ? '允许' : '只读' }}
            </el-tag>
          </template>
        </el-table-column>
        <el-table-column prop="last_test_at" label="最后测试" width="180">
          <template #default="{ row }">
            {{ formatDateTime(row.last_test_at) }}
          </template>
        </el-table-column>
        <el-table-column prop="created_at" label="创建时间" width="180">
          <template #default="{ row }">
            {{ formatDateTime(row.created_at) }}
          </template>
        </el-table-column>
        <el-table-column label="操作" width="260" fixed="right" align="center">
          <template #default="{ row }">
            <el-button v-if="canUpdate(row)" type="primary" link size="small" @click="handleEdit(row)">
              <el-icon><Edit /></el-icon> 编辑
            </el-button>
            <el-button
              type="success"
              link
              size="small"
              @click="handleTestConnection(row)"
              :loading="testingId === row.id"
            >
              <el-icon><Connection /></el-icon> 测试
            </el-button>
            <el-button v-if="canManage(row)" type="warning" link size="small" @click="handlePermission(row)">
              <el-icon><Lock /></el-icon> 权限
            </el-button>
            <el-button
              v-if="hasPermLevel(row, 'query')"
              type="info"
              link
              size="small"
              @click="handlePoolStats(row)"
            >
              <el-icon><Odometer /></el-icon> 连接池
            </el-button>
            <el-button v-if="canDelete(row)" type="danger" link size="small" @click="handleDelete(row)">
              <el-icon><Delete /></el-icon> 删除
            </el-button>
          </template>
        </el-table-column>
        <template #empty>
          <div class="table-empty-state">
            <el-icon :size="32"><Document /></el-icon>
            <p>暂无数据源</p>
          </div>
        </template>
      </el-table>
    </div>

    <div v-if="total > 0" class="pagination-container">
      <el-pagination
        v-model:current-page="currentPage"
        v-model:page-size="pageSize"
        :page-sizes="[10, 20, 50, 100]"
        :total="total"
        layout="total, sizes, prev, pager, next, jumper"
        :pager-count="5"
      />
    </div>

    <el-dialog
      v-model="poolDialogVisible"
      :title="`连接池监控 - ${poolDatasourceName}`"
      width="560px"
      :close-on-click-modal="false"
      @close="stopPoolAutoRefresh"
    >
      <div v-if="poolLoading" class="pool-loading">
        <el-icon class="is-loading" :size="24"><Refresh /></el-icon>
        <span>加载中...</span>
      </div>
      <div v-else-if="!poolData?.has_pool" class="pool-no-support">
        <el-icon :size="32" color="var(--el-color-info)"><WarningFilled /></el-icon>
        <p>{{ poolData?.message || '该数据源类型不支持连接池统计' }}</p>
      </div>
      <div v-else class="pool-stats-content">
        <div class="pool-stats-header">
          <span class="pool-auto-refresh">
            <el-switch v-model="poolAutoRefresh" active-text="自动刷新" @change="togglePoolAutoRefresh" />
          </span>
        </div>

        <div class="pool-overview">
          <div class="pool-gauge-main">
            <svg class="gauge-svg-main" viewBox="0 0 120 120">
              <circle class="gauge-track" cx="60" cy="60" r="50" />
              <circle class="gauge-fill" :class="getUsageGaugeClass()" cx="60" cy="60" r="50"
                :stroke-dasharray="getGaugeDash(poolData?.pool_stats?.open_count || 0, poolData?.pool_config?.max_open)" />
            </svg>
            <div class="gauge-center">
              <span class="gauge-value">{{ poolData?.pool_stats?.open_count ?? '-' }}</span>
              <span class="gauge-label">打开连接</span>
            </div>
            <span class="gauge-title">连接池使用率</span>
            <span class="gauge-sub">{{ poolData?.pool_config?.max_open ? `上限 ${poolData.pool_config.max_open}` : '无限制' }}</span>
          </div>
          <div class="pool-breakdown">
            <div class="breakdown-item">
              <span class="breakdown-dot breakdown-dot-green"></span>
              <span class="breakdown-label">空闲</span>
              <span class="breakdown-value">{{ poolData?.pool_stats?.idle_count ?? '-' }}</span>
            </div>
            <div class="breakdown-item">
              <span class="breakdown-dot breakdown-dot-orange"></span>
              <span class="breakdown-label">使用中</span>
              <span class="breakdown-value">{{ getActiveCount() }}</span>
            </div>
            <div class="breakdown-divider"></div>
            <div class="breakdown-item">
              <span class="breakdown-label">合计</span>
              <span class="breakdown-value breakdown-total">{{ poolData?.pool_stats?.open_count ?? '-' }}</span>
            </div>
          </div>
        </div>

        <el-descriptions :column="2" border size="small" class="pool-config-table">
          <el-descriptions-item label="最大连接数">{{ poolData?.pool_config?.max_open || '无限制' }}</el-descriptions-item>
          <el-descriptions-item label="最大空闲连接数">{{ poolData?.pool_config?.max_idle ?? '-' }}</el-descriptions-item>
          <el-descriptions-item label="连接最大生命周期">{{ formatLifetime(poolData?.pool_config?.max_lifetime) }}</el-descriptions-item>
          <el-descriptions-item label="使用率">
            <template v-if="poolData?.pool_config?.max_open">
              <el-progress
                :percentage="getUsagePercent()"
                :color="getUsageColor()"
                :stroke-width="12"
                :format="(p: number) => p + '%'"
              />
            </template>
            <span v-else class="unlimited-hint">无限制</span>
          </el-descriptions-item>
        </el-descriptions>
      </div>
      <template #footer>
        <el-button @click="poolDialogVisible = false">关闭</el-button>
        <el-button type="primary" @click="loadPoolStats(poolDatasourceId)" :loading="poolLoading">刷新</el-button>
      </template>
    </el-dialog>
  </div>
</template>

/**
 * 数据源列表页面脚本
 * @description 负责数据源列表加载、搜索筛选、测试连接、权限管理、连接池监控、删除
 *
 * 权限体系：
 * - datasource.create / datasource.update / datasource.delete：基础 CRUD 权限
 * - datasource 级细粒度权限：manage > update > download > query > read > delete
 *
 * 连接池监控：
 * - 支持连接池的数据源类型可查看打开连接数、空闲数、使用中数、使用率仪表盘
 * - 支持自动刷新（5 秒间隔）
 *
 * 依赖：datasourceAPI、authStore
 */
<script setup lang="ts">
/**
 * DatasourceList.vue - 数据源列表页面脚本
 *
 * 功能：
 *   展示所有数据源（MySQL / PostgreSQL / SQLite / Redis / RQLite / Hive / StarRocks / Doris / Kafka / Prometheus 等），
 *   支持搜索、类型筛选、分页、编辑、测试连接、权限管理、删除。
 *
 * 权限模型：
 *   - 列表展示时从后端接收 user_permission 字段（read/query/download/update/manage）
 *   - 通过 permWeight 权重表 + hasPermLevel 统一比较用户是否满足操作要求
 *   - 无 manage 权限时禁用编辑/删除按钮
 *
 * 路由：
 *   - 点击"新建" → router.push({ name: 'CreateDatasource' })
 *   - 点击"编辑" → router.push({ name: 'EditDatasource', params: { id } })
 *   - 点击"权限" → router.push({ name: 'DatasourcePermission', params: { id } })
 *
 * @props 无 Props
 * @emits 无 Emits
 */
import { ref, computed, onMounted, onUnmounted, watch } from 'vue'
import { useRouter } from 'vue-router'
import { ElMessage, ElMessageBox } from 'element-plus'
import {
  Plus, Edit, Delete, Document, Search, Refresh, Connection, Lock, Odometer, WarningFilled
} from '@element-plus/icons-vue'
import { datasourceAPI } from '@/api'
import { isHandledError } from '@/utils/api'
import { formatErrorMessage } from '@/utils/error'
import type { Datasource } from '@/types'
import { useAuthStore } from '@/stores/auth'

const router = useRouter()  // 路由：点击编辑时导航到表单页
const authStore = useAuthStore()

// 是否有创建数据源权限（datasource.create）
const canCreate = computed(() => authStore.hasPermission('datasource', 'create'))

// 权限权重表：用于 datasource 级细粒度权限比较
const permWeight: Record<string, number> = {
  manage: 100, update: 50, download: 40, query: 30, read: 20, delete: 10,
}

/**
 * 权限级别比较：判断用户在某个数据源上的权限是否达到要求
 * @param row - 数据源对象（含 user_permission 字段）
 * @param required - 要求的权限级别
 * @returns 是否满足
 */
const hasPermLevel = (row: Datasource, required: string): boolean => {
  const userPerm = permWeight[row.user_permission] || 0
  const reqPerm = permWeight[required] || 0
  return userPerm >= reqPerm
}

/**
 * 判断数据源是否有 update 级别的权限
 * @param {Datasource} row - 当前行数据
 * @returns {boolean} 是否满足条件
 */
const canUpdate = (row: Datasource): boolean => hasPermLevel(row, 'update')

/** 判断用户是否对该数据源拥有 manage 权限（控制权限管理按钮） */
const canManage = (row: Datasource): boolean => hasPermLevel(row, 'manage')

/** 判断是否可删除：manage 权限直接可删，否则需显式 delete 权限 */
const canDelete = (row: Datasource): boolean => {
  if (hasPermLevel(row, 'manage')) return true
  return row.user_permission === 'delete'
}

/** 数据源类型 → 中文展示名的映射表 */
const dsTypeLabels: Record<string, string> = {
  mysql: 'MySQL',
  sqlite: 'SQLite',
  rqlite: 'Rqlite',
  redis: 'Redis',
  hive: 'Hive',
  kyuubi: 'Kyuubi',
  trino: 'Trino',
  spark: 'Spark',
  starrocks: 'StarRocks',
  doris: 'Doris',
}

/** 后端返回的全量数据源列表 */
const datasources = ref<Datasource[]>([])
/** 列表加载中 / 刷新中状态 */
const loading = ref(false)
/** 当前正在测试连接的数据源 ID（用于按钮 loading） */
const testingId = ref<number | null>(null)
/** 搜索关键字（本地模糊匹配） */
const searchQuery = ref('')
/** 数据源类型筛选 */
const filterType = ref<string | null>(null)
/** 当前页码 */
const currentPage = ref(1)
/** 每页条数 */
const pageSize = ref(20)
// 后端返回的真实总数，用于分页器
const total = ref(0)

/**
 * 根据数据源连接测试状态返回 Element Plus Tag 类型
 * @param status - 后端返回的测试状态：success / failed / 其他
 * @returns Tag type：success / danger / info
 */
const getTestStatusType = (status: string) => {
  switch (status) {
    case 'success': return 'success'
    case 'failed': return 'danger'
    default: return 'info'
  }
}

/**
 * 根据测试状态返回中文标签
 * @param status - 后端返回的测试状态
 * @returns 展示用的中文：成功 / 失败 / 未测试
 */
const getTestStatusLabel = (status: string) => {
  switch (status) {
    case 'success': return '成功'
    case 'failed': return '失败'
    default: return '未测试'
  }
}

/**
 * ISO 时间字符串格式化：转换为本地时区可读格式
 * @param dateStr - ISO 时间字符串
 * @returns yyyy/MM/dd HH:mm:ss 格式的时间，空值返回 '-'
 */
const formatDateTime = (dateStr: string) => {
  if (!dateStr) return '-'
  const date = new Date(dateStr)
  return date.toLocaleString('zh-CN', {
    year: 'numeric',
    month: '2-digit',
    day: '2-digit',
    hour: '2-digit',
    minute: '2-digit',
    second: '2-digit'
  })
}

/**
 * 根据数据源类型提取最合适的"主机"展示字段
 * @param row - 数据源对象
 * @returns SQLite 用 path、Redis 用 host:port/rqlite 用 rqlite_hosts/Hive 用 zk_hosts
 */
const getHostDisplay = (row: Datasource): string => {
  if (row.type === 'sqlite') return row.path || '-'
  if (row.type === 'rqlite') return row.rqlite_hosts || row.host || '-'
  if (row.type === 'redis') {
    if (row.host) return `${row.host}:${row.port || 6379}`
    // 哨兵/集群模式地址存储在 config 中
    if (row.config) {
      try {
        const cfg = JSON.parse(row.config)
        if (cfg.sentinel_addrs) return cfg.sentinel_addrs
        if (cfg.cluster_addrs) return cfg.cluster_addrs
      } catch (e) {
        // ignore parse error
      }
    }
    return '-'
  }
  if (['hive', 'kyuubi', 'spark'].includes(row.type)) return row.zk_hosts || row.host || '-'
  return row.host || '-'
}

/**
 * 从后端分页加载数据源列表，支持 search / type 过滤
 * @description 页面初始化、测试连接完成、删除完成后都会调用
 */
const loadDatasources = async () => {
  loading.value = true
  try {
    // 后端分页：将分页与过滤参数一并发给后端
    const params: {
      page: number
      page_size: number
      search?: string
      type?: string
    } = {
      page: currentPage.value,
      page_size: pageSize.value,
    }
    if (searchQuery.value) {
      params.search = searchQuery.value
    }
    if (filterType.value) {
      params.type = filterType.value
    }
    const res = await datasourceAPI.list(params)
    total.value = res.data.total || 0
    datasources.value = res.data.items || []
  } catch (err: unknown) {
    if (!isHandledError(err)) {
      ElMessage.error(formatErrorMessage(err))
    }
  } finally {
    loading.value = false
  }
}

/** 跳转到新建数据源表单页 */
const handleCreate = () => {
  router.push({ name: 'CreateDatasource' })
}

/**
 * 跳转到编辑数据源表单页
 * @param row - 被编辑的数据源对象
 */
const handleEdit = (row: Datasource) => {
  router.push({ name: 'EditDatasource', params: { id: row.id } })
}

/**
 * 触发后端对指定数据源的连接测试，成功后自动刷新列表
 * @param row - 待测试连接的数据源
 */
const handleTestConnection = async (row: Datasource) => {
  testingId.value = row.id
  try {
    await datasourceAPI.testConnection(row.id)
    ElMessage.success('连接测试成功')
    await loadDatasources()
  } catch (err: unknown) {
    if (!isHandledError(err)) {
      ElMessage.error(formatErrorMessage(err))
    }
  } finally {
    testingId.value = null
  }
}

/**
 * 跳转到数据源权限管理页
 * @param row - 目标数据源
 */
const handlePermission = (row: Datasource) => {
  router.push({ name: 'DatasourcePermission', params: { id: row.id } })
}

/**
 * 删除数据源（二次确认），成功后刷新列表
 * @param row - 待删除的数据源对象
 */
const handleDelete = async (row: Datasource) => {
  try {
    await ElMessageBox.confirm(`确定要删除数据源 "${row.name}" 吗？`, '确认删除', {
      confirmButtonText: '确定',
      cancelButtonText: '取消',
      type: 'warning'
    })
    await datasourceAPI.delete(row.id)
    ElMessage.success('数据源已删除')
    await loadDatasources()
  } catch (err: unknown) {
    if (err !== 'cancel' && !isHandledError(err)) {
      ElMessage.error(formatErrorMessage(err))
    }
  }
}

// 过滤条件变化：重置到第 1 页并重新请求后端
// searchQuery 加防抖，避免输入过程中频繁请求
let searchDebounceTimer: ReturnType<typeof setTimeout> | null = null
watch(searchQuery, () => {
  if (searchDebounceTimer) {
    clearTimeout(searchDebounceTimer)
  }
  searchDebounceTimer = setTimeout(() => {
    currentPage.value = 1
    loadDatasources()
  }, 300)
})

watch(filterType, () => {
  currentPage.value = 1
  loadDatasources()
})

// 分页参数变化：重新请求后端对应页
watch([currentPage, pageSize], () => {
  loadDatasources()
})

// 连接池监控
const poolDialogVisible = ref(false)
const poolLoading = ref(false)
const poolDatasourceId = ref(0)
const poolDatasourceName = ref('')
const poolAutoRefresh = ref(false)
let poolRefreshTimer: ReturnType<typeof setInterval> | null = null
const poolData = ref<{
  datasource_id: number
  has_pool: boolean
  message?: string
  pool_stats?: { open_count: number; idle_count: number; in_use: number; max_open: number }
  pool_config?: { max_open: number; max_idle: number; max_lifetime: number }
} | null>(null)

/**
 * 打开数据源连接池统计弹窗
 * @param {Datasource} row - 当前行数据
 */
const handlePoolStats = (row: Datasource) => {
  poolDatasourceId.value = row.id
  poolDatasourceName.value = row.name
  poolDialogVisible.value = true
  loadPoolStats(row.id)
}

/**
 * 加载指定数据源的连接池统计数据
 * @param {number} id - ID
 * @returns {Promise<void>}
 */
const loadPoolStats = async (id: number) => {
  poolLoading.value = true
  try {
    const res = await datasourceAPI.getPoolStats(id)
    poolData.value = (res as any).data as typeof poolData.value
  } catch (err: unknown) {
    if (!isHandledError(err)) {
      ElMessage.error(formatErrorMessage(err))
    }
  } finally {
    poolLoading.value = false
  }
}

/**
 * 计算连接池当前活跃连接数
 */
const getActiveCount = () => {
  if (!poolData.value?.pool_stats) return 0
  const inUse = poolData.value.pool_stats.in_use
  if (inUse !== undefined) return inUse
  return Math.max(0, (poolData.value.pool_stats.open_count || 0) - (poolData.value.pool_stats.idle_count || 0))
}

/**
 * 计算连接池使用率百分比
 */
const getUsagePercent = () => {
  if (!poolData.value?.pool_stats || !poolData.value?.pool_config) return 0
  const maxOpen = poolData.value.pool_config.max_open
  if (!maxOpen) return 0 // max_open=0 表示无限制，不计算使用率
  // 使用率 = 使用中连接数 / 最大连接数，反映实际查询负载
  return Math.round((getActiveCount() / maxOpen) * 100)
}

/**
 * 计算连接池容量使用百分比
 */
const getPoolPercent = () => {
  if (!poolData.value?.pool_stats || !poolData.value?.pool_config) return 0
  const maxOpen = poolData.value.pool_config.max_open
  if (!maxOpen) return 0
  return Math.round((poolData.value.pool_stats.open_count / maxOpen) * 100)
}

/**
 * 根据使用率返回仪表盘颜色
 */
const getUsageColor = () => {
  const p = getUsagePercent()
  if (p >= 90) return '#f56c6c'
  if (p >= 70) return '#e6a23c'
  return '#67c23a'
}

/**
 * 根据使用率返回仪表盘 CSS 类名
 */
const getUsageGaugeClass = () => {
  const p = getPoolPercent()
  if (p >= 90) return 'gauge-fill-red'
  if (p >= 70) return 'gauge-fill-orange'
  return 'gauge-fill-green'
}

/**
 * 计算 SVG 仪表盘 stroke-dasharray 属性值
 * @param {number} value - 值
 * @param {number | undefined} max - max
 */
const getGaugeDash = (value: number, max: number | undefined) => {
  const circumference = 2 * Math.PI * 50 // r=50
  if (!max) return `0 ${circumference}`
  const percent = Math.min(value / max, 1)
  const filled = circumference * percent
  return `${filled} ${circumference - filled}`
}

/**
 * 格式化连接存活时间为人类可读字符串
 * @param {number} seconds - 秒数
 */
const formatLifetime = (seconds?: number) => {
  if (seconds == null) return '-'
  if (seconds < 60) return `${seconds}秒`
  if (seconds < 3600) return `${Math.round(seconds / 60)}分钟`
  return `${Math.round(seconds / 3600)}小时`
}

/**
 * 切换连接池自动刷新开关
 * @param {boolean} val - 值
 */
const togglePoolAutoRefresh = (val: boolean) => {
  if (val) {
    poolRefreshTimer = setInterval(() => {
      if (poolDatasourceId.value) {
        loadPoolStats(poolDatasourceId.value)
      }
    }, 5000)
  } else {
    stopPoolAutoRefresh()
  }
}

/**
 * 停止连接池自动刷新定时器
 */
const stopPoolAutoRefresh = () => {
  poolAutoRefresh.value = false
  if (poolRefreshTimer) {
    clearInterval(poolRefreshTimer)
    poolRefreshTimer = null
  }
}

onUnmounted(() => {
  stopPoolAutoRefresh()
})

onMounted(() => {
  loadDatasources()
})
</script>

<style scoped>
.datasource-list-page {
  display: flex;
  flex-direction: column;
  gap: var(--space-4);
  height: 100%;
  min-height: 0;
}

.page-toolbar {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: var(--space-4);
  padding: var(--space-4);
  background: var(--bg-card);
  border: 1px solid var(--border-subtle);
  border-radius: var(--radius-lg);
  box-shadow: var(--shadow-sm);
}

.toolbar-left {
  display: flex;
  align-items: center;
  gap: var(--space-3);
  flex: 1;
}

.toolbar-right {
  display: flex;
  align-items: center;
  gap: var(--space-3);
}

.search-input {
  width: 280px;
}

.search-input :deep(.el-input__wrapper),
.filter-select :deep(.el-input__wrapper) {
  background: var(--bg-secondary);
  border: 1px solid var(--border-subtle);
  border-radius: var(--radius-md);
  box-shadow: none;
  transition: all var(--duration-normal) var(--ease-out);
}

.search-input :deep(.el-input__wrapper:hover),
.filter-select :deep(.el-input__wrapper:hover) {
  border-color: var(--accent-primary);
  box-shadow: 0 0 0 2px rgba(59, 130, 246, 0.1);
}

.search-input :deep(.el-input__wrapper.is-focus),
.filter-select :deep(.el-input__wrapper.is-focus) {
  border-color: var(--accent-primary);
  box-shadow: 0 0 0 2px rgba(59, 130, 246, 0.2);
}

.filter-select {
  width: 140px;
}

.refresh-btn {
  font-weight: 500;
  background: var(--bg-secondary);
  border: 1px solid var(--border-default);
  color: var(--text-primary);
  border-radius: var(--radius-md);
  box-shadow: none;
  transition: all var(--duration-normal) var(--ease-out);
  padding: 8px 16px;
}

.refresh-btn:hover {
  background: var(--bg-primary);
  border-color: var(--accent-primary);
  color: var(--accent-primary);
  transform: translateY(-2px);
  box-shadow: var(--shadow-sm);
}

.create-btn {
  font-weight: 500;
  background: linear-gradient(135deg, var(--accent-primary) 0%, var(--accent-secondary) 100%);
  border: none;
  color: white;
  border-radius: var(--radius-md);
  box-shadow: 0 4px 12px rgba(59, 130, 246, 0.3);
  transition: all var(--duration-normal) var(--ease-out);
  padding: 8px 20px;
}

.create-btn:hover {
  transform: translateY(-2px);
  box-shadow: 0 6px 20px rgba(59, 130, 246, 0.4);
  filter: brightness(1.05);
}

.table-wrapper {
  flex: 1;
  overflow: hidden;
  display: flex;
  flex-direction: column;
  background: var(--bg-card);
  border: 1px solid var(--border-subtle);
  border-radius: var(--radius-lg);
  box-shadow: var(--shadow-sm);
}

:deep(.el-table) {
  border-radius: var(--radius-lg);
}

:deep(.el-table--border::after),
:deep(.el-table--group::after),
:deep(.el-table::before) {
  display: none;
}

:deep(.el-table tr) {
  transition: background-color var(--duration-normal) var(--ease-out);
}

:deep(.el-table__row:hover) {
  background-color: var(--bg-secondary) !important;
}

.table-empty-state {
  display: flex;
  flex-direction: column;
  align-items: center;
  justify-content: center;
  padding: var(--space-8);
  gap: var(--space-3);
  color: var(--text-muted);
}

.table-empty-state .el-icon {
  opacity: 0.4;
}

.table-empty-state p {
  margin: 0;
  font-size: 0.875rem;
}

.pagination-container {
  display: flex;
  justify-content: center;
  padding: var(--space-6);
  background: var(--bg-card);
  border-radius: var(--radius-lg);
  border: 1px solid var(--border-subtle);
  box-shadow: var(--shadow-sm);
  margin-top: var(--space-4);
}

.pagination-container :deep(.el-pagination) {
  display: flex;
  align-items: center;
  gap: 8px;
}

.pagination-container :deep(.el-pager li) {
  border-radius: var(--radius-md);
  margin: 0 4px;
  transition: all var(--duration-normal) var(--ease-out);
  font-weight: 500;
  height: 36px;
  min-width: 36px;
  line-height: 36px;
}

.pagination-container :deep(.el-pager li.is-active) {
  background: linear-gradient(135deg, var(--accent-primary), #6366f1);
  color: white;
  box-shadow: 0 2px 8px rgba(59, 130, 246, 0.3);
}

/* 连接池监控 */
.pool-loading {
  display: flex;
  align-items: center;
  justify-content: center;
  gap: 8px;
  padding: 40px 0;
  color: var(--text-muted);
  font-size: 14px;
}

.pool-no-support {
  display: flex;
  flex-direction: column;
  align-items: center;
  justify-content: center;
  padding: 40px 0;
  gap: 12px;
  color: var(--text-muted);
}

.pool-no-support p {
  margin: 0;
  font-size: 14px;
}

.pool-stats-content {
  display: flex;
  flex-direction: column;
  gap: 20px;
}

.pool-stats-header {
  display: flex;
  justify-content: flex-end;
}

.pool-overview {
  display: flex;
  align-items: center;
  gap: 32px;
  justify-content: center;
}

.pool-gauge-main {
  display: flex;
  flex-direction: column;
  align-items: center;
  gap: 6px;
  position: relative;
}

.gauge-svg-main {
  width: 130px;
  height: 130px;
  transform: rotate(-90deg);
}

.pool-breakdown {
  display: flex;
  flex-direction: column;
  gap: 12px;
  min-width: 120px;
}

.breakdown-item {
  display: flex;
  align-items: center;
  gap: 8px;
}

.breakdown-dot {
  width: 8px;
  height: 8px;
  border-radius: 50%;
  flex-shrink: 0;
}

.breakdown-dot-green {
  background: var(--accent-success, #67c23a);
}

.breakdown-dot-orange {
  background: var(--accent-warning, #e6a23c);
}

.breakdown-label {
  font-size: 13px;
  color: var(--text-muted);
  min-width: 40px;
}

.breakdown-value {
  font-size: 16px;
  font-weight: 600;
  color: var(--text-primary);
  margin-left: auto;
}

.breakdown-total {
  font-size: 18px;
  font-weight: 700;
}

.breakdown-divider {
  height: 1px;
  background: var(--border-secondary, #ebeef5);
  margin: 2px 0;
}

.gauge-svg {
  width: 100px;
  height: 100px;
  transform: rotate(-90deg);
}

.gauge-track {
  fill: none;
  stroke: var(--bg-tertiary);
  stroke-width: 8;
}

.gauge-fill {
  fill: none;
  stroke-width: 8;
  stroke-linecap: round;
  transition: stroke-dasharray 0.6s ease;
}

.gauge-fill-green {
  stroke: var(--accent-success, #67c23a);
}

.gauge-fill-orange {
  stroke: var(--accent-warning, #e6a23c);
}

.gauge-fill-red {
  stroke: var(--accent-danger, #f56c6c);
}

.gauge-center {
  position: absolute;
  top: 16px;
  width: 130px;
  height: 90px;
  display: flex;
  flex-direction: column;
  align-items: center;
  justify-content: center;
}

.gauge-value {
  font-size: 22px;
  font-weight: 700;
  color: var(--text-primary);
  line-height: 1.2;
}

.gauge-label {
  font-size: 11px;
  color: var(--text-muted);
}

.gauge-title {
  font-size: 13px;
  font-weight: 500;
  color: var(--text-primary);
}

.gauge-sub {
  font-size: 11px;
  color: var(--text-muted);
}

.pool-config-table {
  margin-top: 4px;
}

.unlimited-hint {
  color: var(--text-muted);
  font-size: 13px;
}
</style>
