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
import { useTranslation } from 'react-i18next'
import { formatDateTimeObject } from '@/lib/time'
import {
  Dialog,
  DialogBody,
  DialogContent,
  DialogDescription,
  DialogHeader,
  DialogTitle,
} from '@/components/ui/dialog'
import { Markdown } from '@/components/ui/markdown'

interface AnnouncementDetailModalProps {
  open: boolean
  onOpenChange: (open: boolean) => void
  announcement: {
    title?: string
    content?: string
    tag?: string
    publishDate?: string
    extra?: string
  } | null
}

export function AnnouncementDetailModal({
  open,
  onOpenChange,
  announcement,
}: AnnouncementDetailModalProps) {
  const { t } = useTranslation()
  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className='sm:max-w-lg'>
        <DialogHeader>
          <DialogTitle>{t('dashboard.titles.announcementDetails')}</DialogTitle>
          {announcement?.publishDate && (
            <DialogDescription>
              {t('dashboard.fields.published')}{' '}
              {formatDateTimeObject(new Date(announcement.publishDate))}
            </DialogDescription>
          )}
        </DialogHeader>
        <DialogBody>
          <div className='space-y-4'>
            {announcement?.content && (
              <div>
                <h4 className='mb-2 font-medium'>
                  {t('dashboard.fields.content')}
                </h4>
                <Markdown>{announcement.content}</Markdown>
              </div>
            )}
            {announcement?.extra && (
              <div>
                <h4 className='mb-2 font-medium'>
                  {t('dashboard.titles.additionalInformation')}
                </h4>
                <Markdown className='text-muted-foreground'>
                  {announcement.extra}
                </Markdown>
              </div>
            )}
          </div>
        </DialogBody>
      </DialogContent>
    </Dialog>
  )
}
