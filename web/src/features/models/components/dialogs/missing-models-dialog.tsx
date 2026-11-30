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
import { useEffect, useMemo, useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import { ChevronLeft, ChevronRight, Loader2, Plus, Search } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { useIsMobile } from '@/hooks/use-mobile'
import { Button } from '@/components/ui/button'
import {
  Dialog,
  DialogBody,
  DialogContent,
  DialogDescription,
  DialogHeader,
  DialogTitle,
} from '@/components/ui/dialog'
import {
  Empty,
  EmptyDescription,
  EmptyHeader,
  EmptyMedia,
  EmptyTitle,
} from '@/components/ui/empty'
import { Input } from '@/components/ui/input'
import { StatusBadge } from '@/components/status-badge'
import { getMissingModels } from '../../api'
import { DEFAULT_PAGE_SIZE } from '../../constants'
import { modelsQueryKeys } from '../../lib'
import type { Model } from '../../types'
import { useModels } from '../models-provider'

type MissingModelsDialogProps = {
  open: boolean
  onOpenChange: (open: boolean) => void
}

export function MissingModelsDialog({
  open,
  onOpenChange,
}: MissingModelsDialogProps) {
  const { t } = useTranslation()
  const { setOpen, setCurrentRow } = useModels()
  const isMobile = useIsMobile()
  const [searchTerm, setSearchTerm] = useState('')
  const [currentPage, setCurrentPage] = useState(1)

  const { data, isLoading } = useQuery({
    queryKey: modelsQueryKeys.missing(),
    queryFn: getMissingModels,
    enabled: open,
  })

  const missingModels = useMemo(() => data?.data || [], [data?.data])
  const pageSize = DEFAULT_PAGE_SIZE

  const handleConfigureModel = (modelName: string) => {
    setCurrentRow({ model_name: modelName } as unknown as Model)
    setOpen('create-model')
  }

  useEffect(() => {
    if (open) {
      setSearchTerm('')

      setCurrentPage(1)
    }
  }, [open])

  const filteredModels = useMemo(() => {
    if (!searchTerm.trim()) {
      return missingModels
    }
    const keyword = searchTerm.toLowerCase().trim()
    return missingModels.filter((modelName) =>
      modelName.toLowerCase().includes(keyword)
    )
  }, [missingModels, searchTerm])

  const totalItems = filteredModels.length
  const totalPages =
    totalItems === 0 ? 1 : Math.ceil(totalItems / Math.max(1, pageSize))

  useEffect(() => {
    if (currentPage > totalPages) {
      setCurrentPage(Math.max(1, totalPages))
    }
  }, [currentPage, totalPages])

  const paginatedModels = useMemo(() => {
    const startIndex = (currentPage - 1) * pageSize
    const endIndex = startIndex + pageSize
    return filteredModels.slice(startIndex, endIndex)
  }, [filteredModels, currentPage, pageSize])

  const displayStart = totalItems === 0 ? 0 : (currentPage - 1) * pageSize + 1
  const displayEnd =
    totalItems === 0 ? 0 : Math.min(currentPage * pageSize, totalItems)
  const showPagination = totalItems > pageSize

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className='sm:max-w-2xl' initialFocus={!isMobile}>
        <DialogHeader>
          <DialogTitle>{t('models.errors.missingModels')}</DialogTitle>
          <DialogDescription>
            {t('models.status.thatAreBeingUsedButNotConfiguredInThe')}
          </DialogDescription>
        </DialogHeader>

        <DialogBody>
          {isLoading ? (
            <div className='flex items-center justify-center py-12'>
              <Loader2 className='h-8 w-8 animate-spin' />
            </div>
          ) : missingModels.length === 0 ? (
            <div className='text-muted-foreground py-12 text-center'>
              <p>{t('models.tips.noMissingModelsFound')}</p>
              <p className='text-sm'>
                {t('models.tips.allModelsInUseAreProperlyConfigured')}
              </p>
            </div>
          ) : (
            <div className='flex flex-col gap-3'>
              <div className='flex shrink-0 items-center justify-between gap-3'>
                <div className='text-muted-foreground text-sm whitespace-nowrap'>
                  {t('models.tips.showingStartEndOfTotal', {
                    start: displayStart,
                    end: displayEnd,
                    total: totalItems,
                  })}
                </div>
                <div className='relative w-48'>
                  <Search className='text-muted-foreground pointer-events-none absolute top-1/2 left-3 h-4 w-4 -translate-y-1/2' />
                  <Input
                    value={searchTerm}
                    onChange={(event) => {
                      setSearchTerm(event.target.value)
                      setCurrentPage(1)
                    }}
                    placeholder={t('common.actions.searchModels')}
                    className='pl-9'
                    aria-label={t('models.actions.searchMissingModels')}
                  />
                </div>
              </div>

              {filteredModels.length === 0 ? (
                <Empty className='border'>
                  <EmptyHeader>
                    <EmptyMedia variant='icon'>
                      <Search className='h-5 w-5' />
                    </EmptyMedia>
                    <EmptyTitle>{t('models.fields.noMatchesFound')}</EmptyTitle>
                    <EmptyDescription>
                      {t(
                        'models.tips.tryAdjustingYourSearchToLocateAMissingModel'
                      )}
                    </EmptyDescription>
                  </EmptyHeader>
                </Empty>
              ) : (
                <div className='shrink-0 rounded-lg border'>
                  <div className='divide-y'>
                    {paginatedModels.map((modelName) => (
                      <div
                        key={modelName}
                        className='flex items-center justify-between gap-3 p-3'
                      >
                        <div className='min-w-0 flex-1'>
                          <StatusBadge
                            label={modelName}
                            variant='neutral'
                            copyText={modelName}
                          />
                        </div>
                        <Button
                          size='sm'
                          className='shrink-0 gap-1'
                          onClick={() => handleConfigureModel(modelName)}
                        >
                          <Plus className='h-4 w-4' />
                          {t('home.tips.configure')}
                        </Button>
                      </div>
                    ))}
                  </div>

                  <div className='bg-muted/40 flex items-center justify-between border-t px-3 py-2 text-sm'>
                    <div className='text-muted-foreground text-sm'>
                      {t('common.fields.pageCurrentOfTotal', {
                        current: currentPage,
                        total: totalPages,
                      })}
                    </div>
                    {showPagination && (
                      <div className='flex items-center gap-2'>
                        <Button
                          variant='outline'
                          size='icon'
                          className='h-8 w-8'
                          onClick={() =>
                            setCurrentPage((prev) => Math.max(1, prev - 1))
                          }
                          disabled={currentPage === 1}
                          aria-label={t('models.fields.previousPage')}
                        >
                          <ChevronLeft className='h-4 w-4' />
                        </Button>
                        <Button
                          variant='outline'
                          size='icon'
                          className='h-8 w-8'
                          onClick={() =>
                            setCurrentPage((prev) =>
                              Math.min(totalPages, prev + 1)
                            )
                          }
                          disabled={currentPage === totalPages}
                          aria-label={t('models.fields.nextPage')}
                        >
                          <ChevronRight className='h-4 w-4' />
                        </Button>
                      </div>
                    )}
                  </div>
                </div>
              )}
            </div>
          )}
        </DialogBody>
      </DialogContent>
    </Dialog>
  )
}
