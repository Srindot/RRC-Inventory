<script>
    // The frame around every page: Tabler's horizontal layout. The top bar
    // carries the RRC logo and name, search, the theme switch, notifications
    // and the account menu; the bar below it is the site menu, built from
    // lib/nav.js: one drop-down per section on wide screens, folding behind
    // the menu button into grouped lists on phones.
    import { onMount, tick } from 'svelte';
    import { browser } from '$app/environment';
    import { page } from '$app/stores';
    import { api, clearSession, getUser, loginUrl, refreshUser } from '$lib/auth.js';
    import { ADMIN, canSee, currentPage, navSections } from '$lib/nav.js';
    import NotificationBell from '$lib/NotificationBell.svelte';
    import AnnouncementBanner from '$lib/AnnouncementBanner.svelte';
    import QuickJump from '$lib/QuickJump.svelte';
    import Toast from '$lib/ui/Toast.svelte';
    import IconMenu from '@tabler/icons-svelte-runes/icons/menu-2';
    import IconX from '@tabler/icons-svelte-runes/icons/x';
    import IconSun from '@tabler/icons-svelte-runes/icons/sun';
    import IconMoon from '@tabler/icons-svelte-runes/icons/moon';
    import IconSearch from '@tabler/icons-svelte-runes/icons/search';
    import IconShield from '@tabler/icons-svelte-runes/icons/shield-lock';
    import IconUser from '@tabler/icons-svelte-runes/icons/user';
    import IconLogin from '@tabler/icons-svelte-runes/icons/login-2';
    import IconLogout from '@tabler/icons-svelte-runes/icons/logout';

    let user = null;
    let theme = 'dark';
    let menuOpen = false; // the phone menu
    let openSection = ''; // the section whose drop-down (or phone list) is open
    let userMenu = false;
    let searchOpen = false;

    $: path = $page.url.pathname;
    // The home page also hosts the borrow/return/guide views, opened either
    // with a ?view= link or with shallow routing (page.state), so both count.
    // (url.searchParams can't be read while prerendering, hence the browser check.)
    $: params = browser ? $page.url.searchParams : new URLSearchParams();
    $: view = $page.state?.view || params.get('view') || (params.has('borrow') ? 'borrow' : 'home');
    $: here = currentPage(path, view);
    $: activeSection = here?.section || '';
    $: sections = navSections(user);
    $: isAdmin = canSee({ access: ADMIN }, user);
    $: initial = (user?.name || '?').trim().charAt(0).toUpperCase();
    $: firstName = (user?.name || '').trim().split(/\s+/)[0];

    // Close the menus whenever the page changes
    $: $page.url, (menuOpen = false), (userMenu = false), (openSection = '');

    onMount(async () => {
        theme = document.documentElement.dataset.theme === 'light' ? 'light' : 'dark';
        user = getUser();
        user = await refreshUser();
    });

    // Remembered in this browser; app.html applies it before the first paint
    // on the next visit.
    function toggleTheme() {
        theme = theme === 'dark' ? 'light' : 'dark';
        document.documentElement.dataset.theme = theme;
        document.documentElement.dataset.bsTheme = theme;
        try {
            localStorage.setItem('theme', theme);
        } catch {}
    }

    async function logout() {
        await api('/api/auth/logout', { method: 'POST' }).catch(() => {});
        clearSession();
        location.href = '/';
    }

    // Read at click time: the shell outlives client-side navigation.
    const goLogin = () => (location.href = loginUrl());

    function togglePhoneMenu() {
        menuOpen = !menuOpen;
        // The phone menu opens with the current section unfolded
        openSection = menuOpen ? activeSection : '';
    }

    function toggleSection(key) {
        openSection = openSection === key ? '' : key;
    }

    // Down arrow on a section opens it and moves into its list
    async function sectionKey(e, key) {
        if (e.key !== 'ArrowDown') return;
        e.preventDefault();
        openSection = key;
        await tick();
        /** @type {HTMLElement | null} */ (document.querySelector(`#menu-${key} .dropdown-item`))?.focus();
    }

    // Up/down arrows move through an open list; Esc closes it
    function listKey(e, key) {
        const links = [...e.currentTarget.querySelectorAll('.dropdown-item')];
        const i = links.indexOf(document.activeElement);
        if (e.key === 'ArrowDown' || e.key === 'ArrowUp') {
            e.preventDefault();
            const next = e.key === 'ArrowDown' ? Math.min(i + 1, links.length - 1) : i - 1;
            if (next < 0) document.getElementById(`toggle-${key}`)?.focus();
            else links[next]?.focus();
        } else if (e.key === 'Escape') {
            e.stopPropagation();
            openSection = '';
            document.getElementById(`toggle-${key}`)?.focus();
        }
    }

    function outside(e) {
        if (userMenu && !e.target.closest?.('.user-menu')) userMenu = false;
        if (openSection && !menuOpen && !e.target.closest?.('.site-menu')) openSection = '';
    }
</script>

<svelte:window on:click={outside} on:keydown={(e) => e.key === 'Escape' && ((userMenu = false), (menuOpen = false), (openSection = ''))} />

<div class="page">
    <header class="navbar navbar-expand-lg d-print-none top-bar">
        <div class="container-xl">
            <button
                class="btn btn-ghost-secondary btn-icon d-lg-none me-2"
                type="button"
                aria-controls="site-menu"
                aria-expanded={menuOpen}
                aria-label="Toggle navigation"
                on:click={togglePhoneMenu}
            >
                {#if menuOpen}<IconX size={22} />{:else}<IconMenu size={22} />{/if}
            </button>

            <a class="navbar-brand brand me-auto me-lg-0 pe-0 pe-lg-3" href="/" aria-label="Robotics Research Centre - home">
                <img class="logo hide-theme-light" src="/rrc_logo_header.png" alt="" width="384" height="168" />
                <img class="logo hide-theme-dark" src="/rrc_logo_header_light.png" alt="" width="384" height="168" />
                <span class="brand-text">
                    <span class="brand-title">Robotics Research Centre</span>
                    <span class="brand-sub">Lab Equipment Management</span>
                </span>
            </a>

            <div class="navbar-nav flex-row flex-nowrap order-lg-last align-items-center gap-1 ms-auto">
                <button
                    class="btn btn-ghost-secondary btn-icon"
                    type="button"
                    on:click={() => (searchOpen = true)}
                    aria-label="Search pages and items"
                    aria-keyshortcuts="Control+K Meta+K /"
                    title="Search (Ctrl+K)"
                >
                    <IconSearch size={20} />
                </button>

                <button
                    class="btn btn-ghost-secondary btn-icon"
                    type="button"
                    on:click={toggleTheme}
                    aria-label="Switch to {theme === 'dark' ? 'light' : 'dark'} mode"
                    title="Switch to {theme === 'dark' ? 'light' : 'dark'} mode"
                >
                    {#if theme === 'dark'}<IconSun size={20} />{:else}<IconMoon size={20} />{/if}
                </button>

                {#if user}
                    <NotificationBell />
                    <div class="nav-item dropdown user-menu">
                        <button
                            class="nav-link d-flex lh-1 p-0 px-2 btn btn-link text-reset"
                            type="button"
                            aria-expanded={userMenu}
                            aria-label="Account menu"
                            on:click={() => (userMenu = !userMenu)}
                        >
                            <span class="avatar avatar-sm bg-primary-lt">{initial}</span>
                            <span class="d-none d-xl-block ps-2 text-start">
                                <span class="d-block fw-medium">{firstName}</span>
                                <span class="d-block small text-secondary mt-1">{user.group || 'Account'}</span>
                            </span>
                        </button>
                        <div class="dropdown-menu dropdown-menu-end dropdown-menu-arrow" class:show={userMenu}>
                            <span class="dropdown-header">{user.name}</span>
                            <a class="dropdown-item" href="/account"><IconUser size={18} class="icon dropdown-item-icon" />Your Account</a>
                            {#if isAdmin}
                                <a class="dropdown-item" href="/admin"><IconShield size={18} class="icon dropdown-item-icon" />Admin</a>
                            {/if}
                            <div class="dropdown-divider"></div>
                            <button class="dropdown-item text-danger" type="button" on:click={logout}>
                                <IconLogout size={18} class="icon dropdown-item-icon" />Log out
                            </button>
                        </div>
                    </div>
                {:else if path !== '/login' && path !== '/register'}
                    <button class="btn btn-primary ms-1" type="button" on:click={goLogin}>
                        <IconLogin size={18} class="icon" />
                        <span class="d-none d-sm-inline">Log in</span>
                    </button>
                {/if}
            </div>
        </div>
    </header>

    <header class="navbar-expand-lg d-print-none">
        <div class="collapse navbar-collapse" class:show={menuOpen} id="site-menu">
            <div class="navbar menu-bar">
                <div class="container-xl">
                    <nav class="site-menu w-100" aria-label="Site">
                        <ul class="navbar-nav">
                            {#each sections as section (section.key)}
                                {@const active = section.key === activeSection}
                                {#if section.pages.length === 1}
                                    {@const only = section.pages[0]}
                                    <li class="nav-item" class:active>
                                        <a class="nav-link" href={only.href} aria-current={only === here ? 'page' : undefined}>
                                            <span class="nav-link-icon d-md-none d-lg-inline-block">
                                                <svelte:component this={section.icon} size={20} class="icon" />
                                            </span>
                                            <span class="nav-link-title">{section.key === 'home' ? section.label : only.label}</span>
                                        </a>
                                    </li>
                                {:else}
                                    <li class="nav-item dropdown" class:active>
                                        <button
                                            id="toggle-{section.key}"
                                            class="nav-link dropdown-toggle"
                                            class:show={openSection === section.key}
                                            type="button"
                                            aria-expanded={openSection === section.key}
                                            aria-controls="menu-{section.key}"
                                            on:click={() => toggleSection(section.key)}
                                            on:keydown={(e) => sectionKey(e, section.key)}
                                        >
                                            <span class="nav-link-icon d-md-none d-lg-inline-block">
                                                <svelte:component this={section.icon} size={20} class="icon" />
                                            </span>
                                            <span class="nav-link-title">{section.label}</span>
                                        </button>
                                        <!-- svelte-ignore a11y_no_noninteractive_element_interactions -->
                                        <div
                                            id="menu-{section.key}"
                                            class="dropdown-menu"
                                            class:show={openSection === section.key}
                                            role="group"
                                            aria-label={section.label}
                                            on:keydown={(e) => listKey(e, section.key)}
                                        >
                                            {#each section.pages as p (p.key)}
                                                <a class="dropdown-item" class:active={p === here} href={p.href} aria-current={p === here ? 'page' : undefined}>
                                                    <svelte:component this={p.icon} size={18} class="icon dropdown-item-icon" />
                                                    {p.label}
                                                </a>
                                            {/each}
                                        </div>
                                    </li>
                                {/if}
                            {/each}
                        </ul>
                    </nav>
                </div>
            </div>
        </div>
    </header>

    <QuickJump bind:open={searchOpen} {user} />
    <Toast />

    <div class="page-wrapper">
        <div class="page-body">
            <div class="container-xl">
                {#if user}<AnnouncementBanner />{/if}
                <slot />
            </div>
        </div>
    </div>
</div>

<style>
    .top-bar {
        border-bottom: 1px solid var(--tblr-border-color);
    }

    .menu-bar {
        border-bottom: 1px solid var(--tblr-border-color);
        background: var(--tblr-bg-surface);
        min-height: 3rem;
    }

    .brand {
        display: flex;
        align-items: center;
        gap: 0.75rem;
        min-width: 0;
        color: inherit;
        text-decoration: none;
    }

    .logo {
        height: 40px;
        width: auto;
    }

    /* The dark logo's lettering is white on transparent, which needs no
       plate on the dark theme; light swaps in the black-lettered copy. */
    .brand-text {
        display: flex;
        flex-direction: column;
        line-height: 1.2;
        min-width: 0;
    }

    .brand-title {
        font-size: 1rem;
        font-weight: 600;
        white-space: nowrap;
        overflow: hidden;
        text-overflow: ellipsis;
    }

    .brand-sub {
        font-size: 0.75rem;
        font-weight: 400;
        color: var(--tblr-secondary-color);
    }

    .user-menu {
        position: relative;
    }

    .user-menu .dropdown-menu {
        position: absolute;
        right: 0;
        left: auto;
        top: calc(100% + 0.5rem);
    }

    @media (max-width: 575.98px) {
        .brand-sub {
            display: none;
        }

        .brand-title {
            font-size: 0.9rem;
        }

        .logo {
            height: 32px;
        }

        .brand {
            gap: 0.5rem;
        }
    }

    /* The logo already spells out the centre's name, so phones show only
       the logo and keep the buttons on the same line */
    @media (max-width: 575.98px) {
        .brand-text {
            display: none;
        }
    }

    .top-bar > .container-xl {
        flex-wrap: nowrap;
    }

    /* Section toggles are buttons; keep them looking like the links */
    .site-menu .dropdown-toggle {
        background: none;
        border: 0;
        font: inherit;
    }

    .site-menu .dropdown-menu {
        min-width: 13rem;
    }

    /* Wide screens: each list drops down under its own section */
    @media (min-width: 992px) {
        .site-menu .nav-item.dropdown {
            position: relative;
        }

        .site-menu .dropdown-menu {
            position: absolute;
            top: 100%;
            left: 0;
            margin-top: 0;
        }
    }

    /* Phones: the sections are lists that unfold in place */
    @media (max-width: 991.98px) {
        .site-menu .dropdown-menu {
            position: static;
            border: 0;
            box-shadow: none;
            background: transparent;
            padding-top: 0;
            margin-left: 0.75rem;
        }

        .site-menu .dropdown-toggle {
            width: 100%;
            justify-content: flex-start;
        }
    }
</style>
