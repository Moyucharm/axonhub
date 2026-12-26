import { IconLanguage } from '@tabler/icons-react';
import { useTranslation } from 'react-i18next';
import { useLanguage } from '@/hooks/useLanguage';
import { Button } from '@/components/ui/button';
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuTrigger } from '@/components/ui/dropdown-menu';

const LANGUAGES = [
  { code: 'en', name: 'English' },
  { code: 'zh', name: '中文' },
] as const;

interface LanguageSwitchMenuProps {
  currentLanguage: string;
  onSelect: (code: string) => void;
  disabled?: boolean;
}

function LanguageSwitchMenu({ currentLanguage, onSelect, disabled }: LanguageSwitchMenuProps) {
  const { t } = useTranslation();

  return (
    <DropdownMenu modal={false}>
      <DropdownMenuTrigger asChild>
        <Button variant='ghost' size='sm' className='h-8 w-8 px-0' disabled={disabled}>
          <IconLanguage className='h-4 w-4' />
          <span className='sr-only'>{t('language.toggle')}</span>
        </Button>
      </DropdownMenuTrigger>
      <DropdownMenuContent align='end'>
        {LANGUAGES.map((language) => (
          <DropdownMenuItem
            key={language.code}
            onClick={() => onSelect(language.code)}
            className={currentLanguage === language.code ? 'bg-accent' : ''}
            disabled={disabled}
          >
            {language.name}
          </DropdownMenuItem>
        ))}
      </DropdownMenuContent>
    </DropdownMenu>
  );
}

function LocalLanguageSwitch() {
  const { i18n } = useTranslation();
  const currentLanguage = i18n.language?.toLowerCase().startsWith('zh') ? 'zh' : 'en';

  return (
    <LanguageSwitchMenu
      currentLanguage={currentLanguage}
      onSelect={(code) => {
        void i18n.changeLanguage(code);
      }}
    />
  );
}

function AuthenticatedLanguageSwitch() {
  const { currentLanguage, changeLanguage, isUpdating } = useLanguage();

  return <LanguageSwitchMenu currentLanguage={currentLanguage} onSelect={changeLanguage} disabled={isUpdating} />;
}

export interface LanguageSwitchProps {
  /** Only change client-side i18n without calling authenticated user profile mutations. */
  localOnly?: boolean;
}

export function LanguageSwitch({ localOnly = false }: LanguageSwitchProps = {}) {
  return localOnly ? <LocalLanguageSwitch /> : <AuthenticatedLanguageSwitch />;
}
