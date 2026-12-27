import hooks from 'eslint-plugin-react-hooks'
import ts from 'typescript-eslint'

export default ts.config(
  { ignores: ['dist', 'node_modules'] },
  ...ts.configs.recommendedTypeChecked,
  {
    languageOptions: { parserOptions: { project: ['./tsconfig.json', './tsconfig.sw.json'], tsconfigRootDir: import.meta.dirname } },
    rules: {
      '@typescript-eslint/no-unused-vars': ['error', { argsIgnorePattern: '^_', varsIgnorePattern: '^_', ignoreRestSiblings: true }],
      '@typescript-eslint/consistent-type-imports': 'error',
      // Event handlers may be async; errors are handled in the mutation.
      '@typescript-eslint/no-misused-promises': ['error', { checksVoidReturn: { attributes: false } }],
      // The router throws redirects, and those are not errors.
      '@typescript-eslint/only-throw-error': 'off',
      '@typescript-eslint/no-unsafe-assignment': 'off',
      '@typescript-eslint/no-unsafe-member-access': 'off',
      '@typescript-eslint/no-unsafe-argument': 'off',
      // Newer than Safari 16.4, the oldest browser that is supported.
      'no-restricted-properties': ['error', { object: 'Map', property: 'groupBy' }, { object: 'Object', property: 'groupBy' }, { object: 'Promise', property: 'withResolvers' }, { object: 'Promise', property: 'try' }, { object: 'Array', property: 'fromAsync' }, { object: 'AbortSignal', property: 'any' }, { object: 'URL', property: 'canParse' }, { object: 'URL', property: 'parse' }],
    },
  },
  { files: ['**/*.{ts,tsx}'], ...hooks.configs.flat.recommended },
  {
    files: ['src/**/*.tsx'],
    rules: {
      'no-restricted-syntax': [
        'error',
        { selector: 'JSXText[value=/\\p{L}{2,}/u]:not([value="aktenfuchs"])', message: 'Put UI text into the locales files.' },
        {
          selector: 'JSXAttribute[name.name=/^(title|label|placeholder|alt|aria-label|description)$/] > Literal[value=/\\p{L}{2,}/u]',
          message: 'Put UI text into the locales files.',
        },
      ],
    },
  },
  {
    files: ['mock/**', '**/*.test.{ts,tsx}'],
    rules: { 'no-restricted-syntax': 'off', 'no-restricted-properties': 'off', '@typescript-eslint/no-base-to-string': 'off', '@typescript-eslint/no-floating-promises': 'off' },
  },
  { files: ['**/*.js', '**/*.mjs'], ...ts.configs.disableTypeChecked },
)
