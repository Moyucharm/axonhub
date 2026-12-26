// 职责: 提供公开模型状态页顶栏，含品牌标识、按登录态显示的控制台入口、客户端语言切换与极简明暗主题切换。
// 关联文件:
//   frontend/src/features/public-status/index.tsx
//   frontend/src/features/public-status/data/session.ts
//   frontend/src/components/language-switch.tsx
//   frontend/src/components/theme-switch.tsx
//   frontend/src/locales/en/publicStatus.json
//   frontend/src/locales/zh-CN/publicStatus.json
// 遵循的 Rules:
//   .agents/rules/frontend-general.md
//   .agents/rules/frontend-i18n.md
//   .agents/rules/frontend-ui.md
// 注意事项:
//   语言与主题切换均通过 localOnly / minimal 模式复用全局控件，仅作用于客户端，绝不调用需要登录 JWT 的管理端 GraphQL 变更。

import { IconArrowLeft } from '@tabler/icons-react';
import { Link } from '@tanstack/react-router';
import { useTranslation } from 'react-i18next';
import { appPath } from '@/lib/app-path';
import { LanguageSwitch } from '@/components/language-switch';
import { ThemeSwitch } from '@/components/theme-switch';
import { Button } from '@/components/ui/button';

export interface PublicStatusHeaderProps {
  brandName: string;
  consolePath: string | null;
}

export function PublicStatusHeader({ brandName, consolePath }: PublicStatusHeaderProps) {
  const { t } = useTranslation();

  return (
    <header className='bg-background/95 sticky top-0 z-20 flex h-14 items-center border-b backdrop-blur-sm'>
      <div className='mx-auto flex w-full max-w-7xl items-center justify-between gap-4 px-4 sm:px-6'>
        <div className='flex min-w-0 items-center gap-2.5'>
          <img
            src={appPath('/favicon')}
            alt={brandName}
            className='h-6 w-6 shrink-0 rounded object-contain'
          />
          <span className='truncate text-sm font-semibold'>{brandName}</span>
          <span className='text-muted-foreground/50 text-sm'>/</span>
          <span className='text-muted-foreground truncate text-sm'>{t('publicStatus.title')}</span>
        </div>

        <div className='flex shrink-0 items-center gap-1'>
          {consolePath && (
            <Button
              variant='ghost'
              size='sm'
              asChild
              className='text-muted-foreground hover:text-foreground h-8 gap-1 px-2 text-xs'
            >
              <Link to={consolePath as never}>
                <IconArrowLeft className='h-3.5 w-3.5' />
                <span>{t('publicStatus.console')}</span>
              </Link>
            </Button>
          )}
          <LanguageSwitch localOnly />
          <ThemeSwitch minimal />
        </div>
      </div>
    </header>
  );
}
