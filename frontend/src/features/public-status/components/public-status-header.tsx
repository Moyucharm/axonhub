// 职责: 提供公开模型状态页顶栏，含品牌标识、按登录态显示的控制台入口、客户端语言切换与极简明暗主题切换。
// 关联文件:
//   frontend/src/features/public-status/index.tsx
//   frontend/src/features/public-status/data/session.ts
//   frontend/src/components/theme-switch.tsx
//   frontend/src/locales/en/publicStatus.json
//   frontend/src/locales/zh-CN/publicStatus.json
// 遵循的 Rules:
//   .agents/rules/frontend-general.md
//   .agents/rules/frontend-i18n.md
//   .agents/rules/frontend-ui.md
// 注意事项:
//   语言与主题切换均仅作用于客户端，绝不调用需要登录 JWT 的管理端 GraphQL 变更。

import { useEffect } from 'react';
import { IconArrowLeft, IconCheck, IconLanguage, IconMoon, IconSun } from '@tabler/icons-react';
import { Link } from '@tanstack/react-router';
import { useTranslation } from 'react-i18next';
import { appPath } from '@/lib/app-path';
import { cn } from '@/lib/utils';
import { useTheme } from '@/context/theme-context';
import { Button } from '@/components/ui/button';
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuTrigger } from '@/components/ui/dropdown-menu';

const PUBLIC_LANGUAGES = [
  { code: 'en', name: 'English' },
  { code: 'zh', name: '中文' },
] as const;

function PublicLanguageSwitch() {
  const { i18n, t } = useTranslation();
  const currentLanguage = i18n.language?.toLowerCase().startsWith('zh') ? 'zh' : 'en';

  return (
    <DropdownMenu>
      <DropdownMenuTrigger asChild>
        <Button variant='ghost' size='sm' className='h-8 w-8 px-0'>
          <IconLanguage className='h-4 w-4' />
          <span className='sr-only'>{t('language.toggle')}</span>
        </Button>
      </DropdownMenuTrigger>
      <DropdownMenuContent align='end'>
        {PUBLIC_LANGUAGES.map((language) => (
          <DropdownMenuItem
            key={language.code}
            onClick={() => void i18n.changeLanguage(language.code)}
            className={currentLanguage === language.code ? 'bg-accent' : ''}
          >
            {language.name}
          </DropdownMenuItem>
        ))}
      </DropdownMenuContent>
    </DropdownMenu>
  );
}

function PublicThemeSwitch() {
  const { theme, setTheme } = useTheme();
  const { t } = useTranslation();

  useEffect(() => {
    const isDark =
      theme === 'dark' || (theme === 'system' && window.matchMedia?.('(prefers-color-scheme: dark)').matches);
    const metaThemeColor = document.querySelector("meta[name='theme-color']");
    if (metaThemeColor) {
      metaThemeColor.setAttribute('content', isDark ? '#020817' : '#fff');
    }
  }, [theme]);

  return (
    <DropdownMenu modal={false}>
      <DropdownMenuTrigger asChild>
        <Button variant='ghost' size='sm' className='h-8 w-8 px-0'>
          <IconSun className='h-4 w-4 scale-100 rotate-0 transition-all dark:scale-0 dark:-rotate-90' />
          <IconMoon className='absolute h-4 w-4 scale-0 rotate-90 transition-all dark:scale-100 dark:rotate-0' />
          <span className='sr-only'>{t('theme.toggle')}</span>
        </Button>
      </DropdownMenuTrigger>
      <DropdownMenuContent align='end'>
        <DropdownMenuItem onClick={() => setTheme('light')}>
          {t('theme.light')}
          <IconCheck size={14} className={cn('ml-auto', theme !== 'light' && 'hidden')} />
        </DropdownMenuItem>
        <DropdownMenuItem onClick={() => setTheme('dark')}>
          {t('theme.dark')}
          <IconCheck size={14} className={cn('ml-auto', theme !== 'dark' && 'hidden')} />
        </DropdownMenuItem>
        <DropdownMenuItem onClick={() => setTheme('system')}>
          {t('theme.system')}
          <IconCheck size={14} className={cn('ml-auto', theme !== 'system' && 'hidden')} />
        </DropdownMenuItem>
      </DropdownMenuContent>
    </DropdownMenu>
  );
}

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
          <PublicLanguageSwitch />
          <PublicThemeSwitch />
        </div>
      </div>
    </header>
  );
}
