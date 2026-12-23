import { defineCollection } from 'astro:content';
import { glob } from 'astro/loaders';
import { docsSchema } from '@astrojs/starlight/schema';

// Keep the source in the Go module so both tagged go installs and the website
// build consume exactly the docs from their own revision.
export const collections = {
	docs: defineCollection({
		loader: glob({ base: '../compiler/guide/docs', pattern: '**/[^_]*.{md,mdx}' }),
		schema: docsSchema(),
	}),
};
