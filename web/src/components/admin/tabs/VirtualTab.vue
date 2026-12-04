<template>
  <AdminVirtualAndIntro :libraries="libraries" />
</template>

<script setup lang="ts">
import { useAdminData } from '../../../composables/useAdminData'
import AdminVirtualAndIntro from '../../AdminVirtualAndIntro.vue'

const { libraries } = useAdminData()
</script>
