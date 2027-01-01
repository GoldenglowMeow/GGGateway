package com.gggateway.app

import com.gggateway.gateway.Account
import com.gggateway.gateway.AccountTier
import com.gggateway.gateway.Catalog
import com.gggateway.gateway.CatalogModel
import kotlin.test.Test
import kotlin.test.assertEquals
import kotlin.test.assertFalse
import kotlin.test.assertTrue

class AccountNavigationTest {
    @Test fun explicitManageOpensAccountsButNormalTabsRememberQuota() {
        for (id in listOf("a", null)) {
            val nav = BridgeNavigation()
            nav.openQuotas(id)
            nav.select(MainTab.DASHBOARD)
            nav.select(MainTab.ACCOUNTS)
            assertEquals(AccountSegment.MODELS, nav.accountSegment)
            assertEquals(id, nav.quotaAccountId)
            nav.select(MainTab.DASHBOARD)
            nav.openAccounts()
            assertEquals(MainTab.ACCOUNTS, nav.tab)
            assertEquals(AccountSegment.ACCOUNTS, nav.accountSegment)
        }
    }

    @Test fun parentFiltersLiveUntilTheirRouteIsPopped() {
        val nav = BridgeNavigation()
        for ((parent, child) in listOf(
            Page.Models to Page.Model("model"),
            Page.QuotaSettings to Page.QuotaEdit("model", AccountTier.ULTRA),
        )) {
            nav.open(parent)
            nav.open(child)
            assertTrue(nav.contains(parent))
            nav.back()
            assertTrue(nav.contains(parent))
            nav.back()
            assertFalse(nav.contains(parent))
        }
    }

    @Test fun pausedRegionHasNoSchedulableAccountsInModelDetails() {
        val model = CatalogModel("gemini-3.8-flash")
        val accounts = listOf(Account(signedIn = true, models = listOf(model)))
        val entry = Catalog.merge(accounts).entries.single()
        assertTrue(entry.schedulableAccounts(accounts, regionPaused = true).isEmpty())
        assertEquals(accounts, entry.schedulableAccounts(accounts, regionPaused = false))
    }
}
