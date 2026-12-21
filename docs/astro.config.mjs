// @ts-check
import { defineConfig } from 'astro/config';
import starlight from '@astrojs/starlight';
import starlightLinksValidator from 'starlight-links-validator';
import starlightOpenAPI, { openAPISidebarGroups } from 'starlight-openapi';

// The site is served from https://johnbuluba.github.io/stonksnitch/.
export default defineConfig({
	site: 'https://johnbuluba.github.io',
	base: '/stonksnitch',
	integrations: [
		starlight({
			title: 'stonksnitch',
			description: 'A read-only, self-hosted gateway to your broker accounts.',
			logo: { src: './src/assets/logo.svg', alt: '' },
			customCss: ['./src/styles/theme.css'],
			head: [
				{ tag: 'meta', attrs: { property: 'og:image', content: 'https://johnbuluba.github.io/stonksnitch/og.png' } },
				{ tag: 'meta', attrs: { name: 'twitter:card', content: 'summary_large_image' } },
				{ tag: 'meta', attrs: { name: 'theme-color', content: '#17233b' } },
			],
			social: [{ icon: 'github', label: 'GitHub', href: 'https://github.com/johnbuluba/stonksnitch' }],
			editLink: { baseUrl: 'https://github.com/johnbuluba/stonksnitch/edit/main/docs/' },
			lastUpdated: true,
			plugins: [
				// Broken links between pages fail the build.
				starlightLinksValidator({ exclude: ['/stonksnitch/reference/api/**'] }),
				// The API reference is generated from the same file the server is.
				starlightOpenAPI([{ base: 'reference/api', schema: '../api/openapi.yaml', sidebar: { label: 'API reference', operations: { labels: 'path', badges: true } } }]),
			],
			sidebar: [
				{
					label: 'Start here',
					items: [
						{ label: 'What it is', slug: 'start/what-it-is' },
						{ label: 'Quick start', slug: 'start/quick-start' },
						{ label: 'How to read the figures', slug: 'start/figures' },
					],
				},
				{
					label: 'Install',
					items: [
						{ label: 'Docker', slug: 'install/docker' },
						{ label: 'Kubernetes (Helm)', slug: 'install/kubernetes' },
					],
				},
				{
					label: 'Configuration',
					items: [
						{ label: 'How configuration works', slug: 'configuration/overview' },
						{ label: 'All settings', slug: 'configuration/settings' },
						{ label: 'Connections', slug: 'configuration/connections' },
						{ label: 'Base currency', slug: 'configuration/base-currency' },
						{ label: 'Instruments', slug: 'configuration/instruments' },
					],
				},
				{
					label: 'Brokers',
					items: [
						{ label: 'Overview', slug: 'brokers' },
						{ label: 'Interactive Brokers', slug: 'brokers/interactive-brokers' },
						{ label: 'Freedom24', slug: 'brokers/freedom24' },
						{ label: 'Trading 212', slug: 'brokers/trading212' },
						{ label: 'eToro', slug: 'brokers/etoro' },
					],
				},
				{
					label: 'Sinks',
					items: [
						{ label: 'Overview', slug: 'sinks' },
						{ label: 'Actual Budget', slug: 'sinks/actual-budget' },
						{ label: 'Ghostfolio', slug: 'sinks/ghostfolio' },
						{ label: 'Wealthfolio', slug: 'sinks/wealthfolio' },
					],
				},
				{
					label: 'Using it',
					items: [
						{ label: 'Status page', slug: 'using/status-page' },
						{ label: 'API', slug: 'using/api' },
						{ label: 'CSV and spreadsheets', slug: 'using/csv' },
						{ label: 'Grafana dashboards', slug: 'using/grafana' },
					],
				},
				{
					label: 'Running it',
					items: [
						{ label: 'Monitoring and alerts', slug: 'operations/monitoring' },
						{ label: 'When a sync fails', slug: 'operations/troubleshooting' },
						{ label: 'Logging', slug: 'operations/logging' },
						{ label: 'Upgrading and releases', slug: 'operations/upgrading' },
						{ label: 'Security', slug: 'operations/security' },
					],
				},
				{
					label: 'Reference',
					items: [
						{ label: 'Commands', slug: 'reference/commands' },
						{ label: 'Architecture', slug: 'reference/architecture' },
					],
				},
				...openAPISidebarGroups,
			],
		}),
	],
});
