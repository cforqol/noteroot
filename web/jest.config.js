export default {
  testEnvironment: 'jsdom',
  testMatch: ['**/__tests__/**/*.test.js'],
  transform: {
    '^.+\\.js$': ['babel-jest', { presets: [['@babel/preset-env', { targets: { node: 'current' } }]] }],
  },
  transformIgnorePatterns: ['/node_modules/'],
  collectCoverageFrom: [
    'lib/**/*.js',
    '!**/node_modules/**',
    '!**/vim/**',
    '!lib/turndown*.js', // vendored third-party bundle
  ],
  coverageThreshold: {
    global: {
      // Ratchet floor (#26): measured 93-94% when the 100% bar was waived
      // for the modules still without tests (paste, templates, calendar,
      // html-renderer, pomodoro). Raise as those gain tests; never lower.
      branches: 93,
      functions: 94,
      lines: 94,
      statements: 93,
    },
  },
  setupFilesAfterEnv: ['<rootDir>/__tests__/setup.js'],
  moduleNameMapper: {
    '^/vim/vimwasm\\.js$': '<rootDir>/__tests__/mocks/vimwasm.js',
    '^/lib/vim-mode\\.js$': '<rootDir>/lib/vim-mode.js',
    '^/lib/panels\\.js$': '<rootDir>/lib/panels.js',
    '^/lib/(.*)$': '<rootDir>/lib/$1',
  },
};
