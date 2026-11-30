/*
Copyright (C) 2023-2026 QuantumNous

This program is free software: you can redistribute it and/or modify
it under the terms of the GNU Affero General Public License as
published by the Free Software Foundation, either version 3 of the
License, or (at your option) any later version.

This program is distributed in the hope that it will be useful,
but WITHOUT ANY WARRANTY; without even the implied warranty of
MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE. See the
GNU Affero General Public License for more details.

You should have received a copy of the GNU Affero General Public License
along with this program. If not, see <https://www.gnu.org/licenses/>.

For commercial licensing, please contact support@quantumnous.com
*/
import { useCallback, useEffect, useMemo, useState } from 'react'
import { Check, Copy, Info, Loader2, Settings } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { toast } from 'sonner'
import {
  appTableFeatures,
  type ColumnDef,
  type RowSelectionState,
  type Table as TanStackTable,
  flexRender,
  useTable,
} from '@/lib/tanstack-table'
import { useCopyToClipboard } from '@/hooks/use-copy-to-clipboard'
import { useIsMobile } from '@/hooks/use-mobile'
import { Button } from '@/components/ui/button'
import { Checkbox } from '@/components/ui/checkbox'
import {
  Dialog,
  DialogBody,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from '@/components/ui/dialog'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import {
  Select,
  SelectContent,
  SelectGroup,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from '@/components/ui/select'
import {
  Sheet,
  SheetContent,
  SheetDescription,
  SheetFooter,
  SheetHeader,
  SheetTitle,
} from '@/components/ui/sheet'
import { Switch } from '@/components/ui/switch'
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from '@/components/ui/table'
import {
  Tooltip,
  TooltipContent,
  TooltipTrigger,
} from '@/components/ui/tooltip'
import { DataTableBulkActions as BulkActionsToolbar } from '@/components/data-table'
import { DataTablePagination } from '@/components/data-table/pagination'
import {
  sideDrawerContentClassName,
  sideDrawerFooterClassName,
  sideDrawerFormClassName,
  sideDrawerHeaderClassName,
} from '@/components/drawer-layout'
import { StatusBadge } from '@/components/status-badge'
import { formatResponseTime, handleTestChannel } from '../../lib'
import { useChannels } from '../channels-provider'

type ChannelTestDialogProps = {
  open: boolean
  onOpenChange: (open: boolean) => void
}

type ModelRow = {
  model: string
}

type TestStatus = 'idle' | 'testing' | 'success' | 'error'

type TestResult = {
  status: TestStatus
  responseTime?: number
  error?: string
  errorCode?: string
}

const endpointTypeOptions: Array<{ value: string; label: string }> = [
  { value: 'auto', label: 'channels.fields.autoDetectDefault' },
  { value: 'openai', label: 'channels.fields.endpointOpenAiChat' },
  {
    value: 'openai-response',
    label: 'channels.fields.endpointOpenAiResponses',
  },
  {
    value: 'openai-response-compact',
    label: 'channels.fields.endpointOpenAiResponseCompaction',
  },
  { value: 'anthropic', label: 'channels.fields.endpointAnthropicMessages' },
  {
    value: 'gemini',
    label: 'channels.fields.endpointGeminiGenerateContent',
  },
  { value: 'jina-rerank', label: 'channels.fields.endpointJinaRerank' },
  {
    value: 'image-generation',
    label: 'channels.fields.endpointImageGeneration',
  },
  { value: 'embeddings', label: 'channels.fields.endpointEmbeddings' },
]

const STREAM_INCOMPATIBLE_ENDPOINTS = new Set([
  'embeddings',
  'image-generation',
  'jina-rerank',
  'openai-response-compact',
])

const TOOL_INCOMPATIBLE_ENDPOINTS = new Set([
  'embeddings',
  'image-generation',
  'jina-rerank',
  'openai-response-compact',
])

const MODEL_PRICE_ERROR_CODE = 'model_price_error'
const TOOL_NOT_SUPPORTED_ERROR_CODE = 'tool_not_supported'
const FAILURE_SUMMARY_MAX_LENGTH = 96

type FailureStatusDisplay = {
  summary: string
  details?: string
}

type FailureDetailsState = {
  model: string
  summary: string
  details: string
}

function normalizeInlineError(errorText: string) {
  return errorText.replace(/\s+/g, ' ').trim()
}

function getFirstErrorLine(errorText: string) {
  return errorText
    .split(/\r?\n/)
    .map((line) => line.trim())
    .find(Boolean)
}

function truncateFailureSummary(summary: string) {
  if (summary.length <= FAILURE_SUMMARY_MAX_LENGTH) {
    return summary
  }

  return `${summary.slice(0, FAILURE_SUMMARY_MAX_LENGTH).trimEnd()}...`
}

function getFailureStatusDisplay({
  errorText,
  fallbackSummary,
  isModelPriceError,
  modelPriceSummary,
  isToolNotSupported,
  toolNotSupportedSummary,
}: {
  errorText?: string
  fallbackSummary: string
  isModelPriceError: boolean
  modelPriceSummary: string
  isToolNotSupported: boolean
  toolNotSupportedSummary: string
}): FailureStatusDisplay {
  const rawError = errorText?.trim()

  if (!rawError) {
    return {
      summary: isToolNotSupported ? toolNotSupportedSummary : fallbackSummary,
    }
  }

  if (isModelPriceError) {
    return {
      summary: modelPriceSummary,
      details: rawError === modelPriceSummary ? undefined : rawError,
    }
  }

  if (isToolNotSupported) {
    return {
      summary: toolNotSupportedSummary,
      details:
        rawError === toolNotSupportedSummary ||
        normalizeInlineError(rawError) ===
          normalizeInlineError(toolNotSupportedSummary)
          ? undefined
          : rawError,
    }
  }

  const firstLine = getFirstErrorLine(rawError) ?? rawError
  const summary = truncateFailureSummary(normalizeInlineError(firstLine))
  const normalizedRawError = normalizeInlineError(rawError)

  return {
    summary,
    details: summary === normalizedRawError ? undefined : rawError,
  }
}

function getTestTableColumnClass(columnId: string) {
  switch (columnId) {
    case 'select':
      return 'w-10 min-w-10'
    case 'model':
      return 'w-auto whitespace-nowrap'
    case 'status':
      return 'w-70 min-w-70 max-w-70 whitespace-normal'
    case 'actions':
      return 'bg-popover sticky right-0 z-20 w-24 min-w-24 border-l shadow-[-8px_0_8px_-8px_rgb(0_0_0_/_0.2)] whitespace-nowrap sm:w-28 sm:min-w-28'
    default:
      return undefined
  }
}

export function ChannelTestDialog({
  open,
  onOpenChange,
}: ChannelTestDialogProps) {
  const { t } = useTranslation()
  const { currentRow } = useChannels()
  const [endpointType, setEndpointType] = useState('auto')
  const [isStreamTest, setIsStreamTest] = useState(false)
  const [isToolTest, setIsToolTest] = useState(false)
  const [searchTerm, setSearchTerm] = useState('')
  const [testResults, setTestResults] = useState<Record<string, TestResult>>({})
  const [rowSelection, setRowSelection] = useState<RowSelectionState>({})
  const [testingModels, setTestingModels] = useState<Set<string>>(
    () => new Set()
  )
  const [isBatchTesting, setIsBatchTesting] = useState(false)
  const [failureDetails, setFailureDetails] =
    useState<FailureDetailsState | null>(null)
  const [pagination, setPagination] = useState({
    pageIndex: 0,
    pageSize: 10,
  })

  const resetState = useCallback(() => {
    setEndpointType('auto')
    setIsStreamTest(false)
    setIsToolTest(false)
    setSearchTerm('')
    setTestResults({})
    setRowSelection({})
    setTestingModels(() => new Set())
    setIsBatchTesting(false)
    setFailureDetails(null)
    setPagination({ pageIndex: 0, pageSize: 10 })
  }, [])

  useEffect(() => {
    if (open && currentRow) {
      resetState()
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [open, currentRow?.id, resetState])

  const streamDisabled = STREAM_INCOMPATIBLE_ENDPOINTS.has(endpointType)
  const toolDisabled = TOOL_INCOMPATIBLE_ENDPOINTS.has(endpointType)

  useEffect(() => {
    if (streamDisabled) {
      setIsStreamTest(false)
    }
  }, [streamDisabled])

  useEffect(() => {
    if (toolDisabled) {
      setIsToolTest(false)
    }
  }, [toolDisabled])

  const modelsValue = currentRow?.models ?? ''
  const defaultTestModel = currentRow?.test_model?.trim()

  const models = useMemo(() => {
    if (!modelsValue) return []
    return modelsValue
      .split(',')
      .map((model) => model.trim())
      .filter(Boolean)
  }, [modelsValue])

  const filteredModels = useMemo(() => {
    if (!searchTerm) return models
    const keyword = searchTerm.toLowerCase()
    return models.filter((model) => model.toLowerCase().includes(keyword))
  }, [models, searchTerm])

  useEffect(() => {
    setPagination((prev) => ({ ...prev, pageIndex: 0 }))
  }, [searchTerm, modelsValue])

  const tableData = useMemo<ModelRow[]>(
    () => filteredModels.map((model) => ({ model })),
    [filteredModels]
  )

  const markModelTesting = useCallback((key: string, isTesting: boolean) => {
    setTestingModels((prev) => {
      const next = new Set(prev)
      if (isTesting) {
        next.add(key)
      } else {
        next.delete(key)
      }
      return next
    })
  }, [])

  const updateTestResult = useCallback((key: string, result: TestResult) => {
    setFailureDetails((current) => (current?.model === key ? null : current))
    setTestResults((prev) => ({
      ...prev,
      [key]: result,
    }))
  }, [])

  const testSingleModel = useCallback(
    async (model: string, silent = false): Promise<TestResult | undefined> => {
      if (!currentRow) return

      markModelTesting(model, true)
      updateTestResult(model, { status: 'testing' })
      let finalResult: TestResult | undefined

      try {
        await handleTestChannel(
          currentRow.id,
          {
            testModel: model,
            endpointType: endpointType === 'auto' ? undefined : endpointType,
            stream: isStreamTest || undefined,
            tool: isToolTest || undefined,
            silent,
          },
          (success, responseTime, error, errorCode) => {
            finalResult = {
              status: success ? 'success' : 'error',
              responseTime,
              error,
              errorCode,
            }
            updateTestResult(model, finalResult)
          }
        )
      } catch (error: unknown) {
        finalResult = {
          status: 'error',
          error:
            error instanceof Error
              ? error.message
              : t('channels.status.testFailed'),
        }
        updateTestResult(model, finalResult)
      } finally {
        markModelTesting(model, false)
      }
      return finalResult
    },
    [
      currentRow,
      endpointType,
      isStreamTest,
      isToolTest,
      markModelTesting,
      t,
      updateTestResult,
    ]
  )

  const handleBatchTest = useCallback(
    async (modelsToTest: string[]) => {
      if (!modelsToTest.length) return

      setIsBatchTesting(true)
      try {
        const settled = await Promise.allSettled(
          modelsToTest.map((modelName) => testSingleModel(modelName, true))
        )
        const results = settled
          .map((result) =>
            result.status === 'fulfilled' ? result.value : undefined
          )
          .filter((result): result is TestResult => Boolean(result))
        const successCount = results.filter(
          (result) => result.status === 'success'
        ).length
        const failedCount = modelsToTest.length - successCount
        if (failedCount > 0) {
          toast.error(
            t(
              'channels.status.batchTestCompletedSuccessSucceededFailedFailed',
              {
                success: successCount,
                failed: failedCount,
              }
            )
          )
        } else {
          toast.success(
            t('channels.status.batchTestCompletedCountSucceeded', {
              count: successCount,
            })
          )
        }
      } finally {
        setIsBatchTesting(false)
        setRowSelection({})
      }
    },
    [t, testSingleModel]
  )

  const handleClose = () => {
    resetState()
    onOpenChange(false)
  }

  const isAnyTesting = testingModels.size > 0 || isBatchTesting

  const columns = useMemo<ColumnDef<ModelRow>[]>(
    () => [
      {
        id: 'select',
        header: ({ table }) => (
          <Checkbox
            checked={table.getIsAllPageRowsSelected()}
            indeterminate={
              table.getIsSomePageRowsSelected() &&
              !table.getIsAllPageRowsSelected()
            }
            onCheckedChange={(value) =>
              table.toggleAllPageRowsSelected(!!value)
            }
            aria-label={t('channels.placeholders.selectAllModels')}
          />
        ),
        cell: ({ row }) => (
          <Checkbox
            checked={row.getIsSelected()}
            onCheckedChange={(value) => row.toggleSelected(!!value)}
            aria-label={t('channels.placeholders.selectModelModel', {
              model: row.original.model,
            })}
          />
        ),
        enableSorting: false,
        enableHiding: false,
        size: 40,
      },
      {
        accessorKey: 'model',
        header: t('common.fields.model'),
        cell: ({ row }) => {
          const model = row.original.model
          const isDefault = defaultTestModel === model

          return (
            <div className='flex w-max items-center gap-2 whitespace-nowrap'>
              <span className='font-medium whitespace-nowrap' title={model}>
                {model}
              </span>
              {isDefault && (
                <StatusBadge
                  label={t('common.fields.default')}
                  variant='info'
                  size='sm'
                  copyable={false}
                />
              )}
            </div>
          )
        },
      },
      {
        id: 'status',
        header: t('channels.fields.status'),
        cell: ({ row }) => {
          const model = row.original.model
          const result = testResults[model]
          return (
            <TestStatusCell
              result={result}
              model={model}
              onOpenDetails={setFailureDetails}
            />
          )
        },
        enableSorting: false,
        size: 220,
      },
      {
        id: 'actions',
        header: t('channels.fields.actions'),
        cell: ({ row }) => {
          const model = row.original.model
          const isTestingModel = testingModels.has(model)

          return (
            <Button
              variant='outline'
              size='sm'
              onClick={() => testSingleModel(model)}
              disabled={isTestingModel || isBatchTesting}
            >
              {isTestingModel && (
                <Loader2 className='mr-2 h-4 w-4 animate-spin' />
              )}
              {t('channels.fields.test')}
            </Button>
          )
        },
        enableSorting: false,
        size: 120,
      },
    ],
    [
      defaultTestModel,
      isBatchTesting,
      t,
      testResults,
      testingModels,
      testSingleModel,
    ]
  )

  const table = useTable({
    features: appTableFeatures,
    data: tableData,
    columns,
    state: {
      rowSelection,
      pagination,
    },
    enableRowSelection: true,
    getRowId: (row) => row.model,
    onRowSelectionChange: setRowSelection,
    onPaginationChange: setPagination,
  })

  if (!currentRow) {
    return null
  }

  return (
    <>
      <Dialog open={open} onOpenChange={handleClose}>
        <DialogContent className='sm:max-w-5xl'>
          <DialogHeader>
            <DialogTitle>
              {t('channels.fields.testChannelConnection')}
            </DialogTitle>
            <DialogDescription>
              {t('channels.fields.testConnectivityFor')}{' '}
              <strong>{currentRow.name}</strong>
            </DialogDescription>
          </DialogHeader>

          <DialogBody>
            <div className='space-y-4'>
              <div className='grid gap-4 lg:grid-cols-3'>
                <div className='grid min-w-0 gap-2 lg:col-span-1'>
                  <Label htmlFor='endpoint-type'>
                    {t('channels.fields.endpointType')}
                  </Label>
                  <Select
                    items={[
                      ...endpointTypeOptions.map((option) => {
                        const itemValue = option.value
                        return { value: itemValue, label: t(option.label) }
                      }),
                    ]}
                    value={endpointType}
                    onValueChange={(v) => v !== null && setEndpointType(v)}
                  >
                    <SelectTrigger
                      id='endpoint-type'
                      className='h-auto min-h-9 w-full min-w-0 py-2 whitespace-normal'
                    >
                      <SelectValue
                        placeholder={t('channels.fields.autoDetectDefault')}
                        className='line-clamp-2 text-left break-all whitespace-normal'
                      />
                    </SelectTrigger>
                    <SelectContent
                      alignItemWithTrigger={false}
                      className='max-w-[min(90vw,42rem)]'
                    >
                      <SelectGroup>
                        {endpointTypeOptions.map((option) => {
                          const itemValue = option.value
                          return (
                            <SelectItem
                              key={itemValue}
                              value={itemValue}
                              className='whitespace-normal'
                            >
                              <span className='block break-all'>
                                {t(option.label)}
                              </span>
                            </SelectItem>
                          )
                        })}
                      </SelectGroup>
                    </SelectContent>
                  </Select>
                  <p className='text-muted-foreground text-xs'>
                    {t(
                      'channels.status.overrideTheEndpointUsedForTestingLeaveEmptyTo'
                    )}
                  </p>
                </div>
                <div className='grid gap-2'>
                  <Label htmlFor='stream-toggle'>
                    {t('channels.fields.streamMode')}
                  </Label>
                  <div className='flex items-center gap-2'>
                    <Switch
                      id='stream-toggle'
                      checked={isStreamTest}
                      onCheckedChange={setIsStreamTest}
                      disabled={streamDisabled}
                    />
                    <span className='text-sm'>
                      {isStreamTest
                        ? t('channels.status.enabled')
                        : t('channels.status.disabled')}
                    </span>
                  </div>
                  <p className='text-muted-foreground text-xs'>
                    {t('channels.actions.enableStreamingModeForTheTestRequest')}
                  </p>
                </div>
                <div className='grid gap-2'>
                  <Label htmlFor='tool-toggle'>
                    {t('channels.fields.toolTest')}
                  </Label>
                  <div className='flex items-center gap-2'>
                    <Switch
                      id='tool-toggle'
                      checked={isToolTest}
                      onCheckedChange={setIsToolTest}
                      disabled={toolDisabled}
                    />
                    <span className='text-sm'>
                      {isToolTest
                        ? t('channels.status.enabled')
                        : t('channels.status.disabled')}
                    </span>
                  </div>
                  <p className='text-muted-foreground text-xs'>
                    {toolDisabled
                      ? t(
                          'channels.tips.toolTestIsUnavailableForTheSelectedEndpoint'
                        )
                      : t(
                          'channels.actions.enableToolCallingTestForCompatibleEndpoints'
                        )}
                  </p>
                </div>
              </div>

              <div className='space-y-3 max-sm:has-[div[role="toolbar"]]:pb-16'>
                <div className='flex flex-col gap-2 sm:flex-row sm:items-center sm:justify-between'>
                  <div>
                    <p className='text-sm font-medium'>
                      {t('channels.titles.channelModels')}
                    </p>
                    <p className='text-muted-foreground text-xs'>
                      {t('channels.placeholders.selectModelsToRunBatchTests')}
                    </p>
                  </div>
                  <Input
                    placeholder={t('channels.actions.filterModels')}
                    value={searchTerm}
                    onChange={(e) => setSearchTerm(e.target.value)}
                    className='sm:w-64'
                  />
                </div>

                <div className='space-y-3'>
                  <div
                    className='overflow-hidden rounded-md border'
                    role='region'
                    aria-label={t('channels.titles.channelModels')}
                  >
                    <div className='max-h-90 overflow-auto **:data-[slot=table-container]:overflow-visible'>
                      <Table className='w-max min-w-full table-auto'>
                        <colgroup>
                          <col className='w-10 min-w-10' />
                          <col className='w-auto' />
                          <col className='w-70' />
                          <col className='w-24 sm:w-28' />
                        </colgroup>
                        <TableHeader>
                          {table.getHeaderGroups().map((headerGroup) => (
                            <TableRow key={headerGroup.id}>
                              {headerGroup.headers.map((header) => (
                                <TableHead
                                  key={header.id}
                                  className={getTestTableColumnClass(
                                    header.column.id
                                  )}
                                >
                                  {header.isPlaceholder
                                    ? null
                                    : flexRender(
                                        header.column.columnDef.header,
                                        header.getContext()
                                      )}
                                </TableHead>
                              ))}
                            </TableRow>
                          ))}
                        </TableHeader>
                        <TableBody>
                          {table.getRowModel().rows.length ? (
                            table.getRowModel().rows.map((row) => (
                              <TableRow
                                key={row.id}
                                data-state={
                                  row.getIsSelected() ? 'selected' : undefined
                                }
                              >
                                {row.getVisibleCells().map((cell) => (
                                  <TableCell
                                    key={cell.id}
                                    className={getTestTableColumnClass(
                                      cell.column.id
                                    )}
                                  >
                                    {flexRender(
                                      cell.column.columnDef.cell,
                                      cell.getContext()
                                    )}
                                  </TableCell>
                                ))}
                              </TableRow>
                            ))
                          ) : (
                            <TableRow>
                              <TableCell
                                colSpan={table.getVisibleLeafColumns().length}
                                className='text-muted-foreground h-16 text-center text-sm'
                              >
                                {models.length
                                  ? t('channels.tips.noModelsMatchSearch')
                                  : t('channels.tips.noConfiguredModels')}
                              </TableCell>
                            </TableRow>
                          )}
                        </TableBody>
                      </Table>
                    </div>
                  </div>

                  <DataTablePagination table={table} />
                </div>

                <TestModelsBulkActions
                  table={table}
                  disabled={isAnyTesting}
                  onTestSelected={handleBatchTest}
                />
              </div>
            </div>
          </DialogBody>

          <DialogFooter>
            <Button variant='outline' onClick={handleClose}>
              {t('common.actions.close')}
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
      <FailureDetailsSheet
        details={failureDetails}
        onOpenChange={(sheetOpen) => {
          if (!sheetOpen) {
            setFailureDetails(null)
          }
        }}
      />
    </>
  )
}

function TestStatusCell({
  result,
  model,
  onOpenDetails,
}: {
  result?: TestResult
  model: string
  onOpenDetails: (details: FailureDetailsState) => void
}) {
  const { t } = useTranslation()

  if (!result || result.status === 'idle') {
    return (
      <StatusBadge
        label={t('channels.fields.notTested')}
        variant='neutral'
        copyable={false}
      />
    )
  }

  if (result.status === 'testing') {
    return (
      <div className='text-muted-foreground flex min-w-0 items-center gap-2 text-sm'>
        <Loader2 className='h-4 w-4 shrink-0 animate-spin' />
        <span className='truncate'>{t('channels.tips.testing')}</span>
      </div>
    )
  }

  if (result.status === 'success') {
    return (
      <div className='flex min-w-0 flex-col gap-1 text-xs'>
        <StatusBadge
          label={t('channels.status.success')}
          variant='success'
          copyable={false}
        />
        {typeof result.responseTime === 'number' && (
          <span className='text-muted-foreground truncate'>
            {formatResponseTime(result.responseTime, t)}
          </span>
        )}
      </div>
    )
  }

  return (
    <FailureStatusContent
      result={result}
      model={model}
      onOpenDetails={onOpenDetails}
    />
  )
}

function FailureStatusContent({
  result,
  model,
  onOpenDetails,
}: {
  result: TestResult
  model: string
  onOpenDetails: (details: FailureDetailsState) => void
}) {
  const { t } = useTranslation()
  const errorText = result.error?.trim()
  const isModelPriceError = result.errorCode === MODEL_PRICE_ERROR_CODE
  const isToolNotSupported = result.errorCode === TOOL_NOT_SUPPORTED_ERROR_CODE
  const modelPriceSummary = t(
    'channels.tips.modelPriceIsNotConfiguredPleaseCompleteModelPricing'
  )
  const toolNotSupportedSummary = t('channels.status.toolNotSupported')
  const { summary, details } = getFailureStatusDisplay({
    errorText,
    fallbackSummary: t('channels.status.testFailed'),
    isModelPriceError,
    modelPriceSummary,
    isToolNotSupported,
    toolNotSupportedSummary,
  })
  const statusLabel = isToolNotSupported
    ? toolNotSupportedSummary
    : t('channels.errors.failed')

  return (
    <div className='flex min-w-0 flex-col gap-1.5 text-xs whitespace-normal'>
      <StatusBadge
        label={statusLabel}
        variant={isToolNotSupported ? 'warning' : 'danger'}
        copyable={false}
      />
      {!isToolNotSupported && (
        <p className='text-muted-foreground line-clamp-2 min-w-0 leading-snug wrap-break-word'>
          {summary}
        </p>
      )}
      {isToolNotSupported && details && (
        <p className='text-muted-foreground line-clamp-2 min-w-0 leading-snug wrap-break-word'>
          {truncateFailureSummary(normalizeInlineError(details))}
        </p>
      )}
      <div className='flex min-w-0 flex-wrap items-center gap-1.5'>
        {isModelPriceError && (
          <Button
            variant='outline'
            size='sm'
            className='h-7 w-fit px-2 text-xs'
            onClick={() =>
              window.open('/system-settings/billing/model-pricing', '_blank')
            }
          >
            <Settings className='mr-1 h-3 w-3 shrink-0' />
            {t('channels.titles.goToSettings')}
          </Button>
        )}
        {details && (
          <Button
            variant='ghost'
            size='sm'
            className='h-7 w-fit px-2 text-xs'
            aria-haspopup='dialog'
            onClick={() => onOpenDetails({ model, summary, details })}
          >
            <Info className='mr-1 h-3 w-3 shrink-0' />
            {t('auditLogs.titles.details')}
          </Button>
        )}
      </div>
    </div>
  )
}

function FailureDetailsSheet({
  details,
  onOpenChange,
}: {
  details: FailureDetailsState | null
  onOpenChange: (open: boolean) => void
}) {
  const { t } = useTranslation()
  const isMobile = useIsMobile()
  const { copiedText, copyToClipboard } = useCopyToClipboard({ notify: false })

  return (
    <Sheet open={Boolean(details)} onOpenChange={onOpenChange}>
      <SheetContent
        side={isMobile ? 'bottom' : 'right'}
        className={
          isMobile
            ? sideDrawerContentClassName('h-auto max-h-[85dvh] rounded-t-xl')
            : sideDrawerContentClassName('sm:max-w-lg')
        }
      >
        {details && (
          <>
            <SheetHeader className={sideDrawerHeaderClassName('sm:px-5')}>
              <SheetTitle className='pr-10'>
                {t('auditLogs.titles.details')}
              </SheetTitle>
              <SheetDescription className='pr-10 wrap-break-word'>
                {details.model}
              </SheetDescription>
            </SheetHeader>
            <div className={sideDrawerFormClassName('gap-4 sm:px-5')}>
              <section className='space-y-1'>
                <div className='text-muted-foreground text-xs font-medium'>
                  {t('common.fields.model')}
                </div>
                <p className='text-sm font-medium break-all'>{details.model}</p>
              </section>
              <section className='space-y-1'>
                <div className='text-muted-foreground text-xs font-medium'>
                  {t('channels.errors.failed')}
                </div>
                <p className='text-muted-foreground text-sm leading-relaxed wrap-break-word'>
                  {details.summary}
                </p>
              </section>
              <section className='space-y-2'>
                <div className='text-muted-foreground text-xs font-medium'>
                  {t('auditLogs.titles.details')}
                </div>
                <pre className='bg-muted/30 text-muted-foreground m-0 max-w-full rounded-md border p-3 text-xs leading-relaxed wrap-break-word whitespace-pre-wrap'>
                  {details.details}
                </pre>
              </section>
            </div>
            <SheetFooter className={sideDrawerFooterClassName('sm:px-5')}>
              <Button
                variant='outline'
                className='w-full sm:w-auto'
                onClick={() => copyToClipboard(details.details)}
              >
                {copiedText === details.details ? (
                  <Check className='mr-2 h-4 w-4 text-green-600' />
                ) : (
                  <Copy className='mr-2 h-4 w-4' />
                )}
                {t('channels.actions.copy')}
              </Button>
            </SheetFooter>
          </>
        )}
      </SheetContent>
    </Sheet>
  )
}

function TestModelsBulkActions({
  table,
  disabled,
  onTestSelected,
}: {
  table: TanStackTable<ModelRow>
  disabled?: boolean
  onTestSelected: (models: string[]) => void
}) {
  const { t } = useTranslation()
  const selectedRows = table.getFilteredSelectedRowModel().rows
  const selectedModels = selectedRows.map((row) => row.original.model)

  const buttonLabel =
    selectedModels.length > 0
      ? t('channels.fields.testCountSelected', { count: selectedModels.length })
      : t('channels.titles.testSelectedModels')

  return (
    <BulkActionsToolbar table={table} entityName='model'>
      <Tooltip>
        <TooltipTrigger
          render={
            <Button
              size='sm'
              onClick={() => onTestSelected(selectedModels)}
              disabled={disabled || selectedModels.length === 0}
            />
          }
        >
          {disabled ? (
            <>
              <Loader2 className='mr-2 h-4 w-4 animate-spin' />
              {t('channels.tips.testing')}
            </>
          ) : (
            buttonLabel
          )}
        </TooltipTrigger>
        <TooltipContent>
          <p>{t('channels.actions.runTestsForTheSelectedModels')}</p>
        </TooltipContent>
      </Tooltip>
    </BulkActionsToolbar>
  )
}
