import type {
  ContainerInfo,
  ContainerMinuteBucket,
  ContainerStats,
  Stack,
  UnmanagedContainer,
  VolumeInfo,
} from './api';

export interface CachedStackDetail {
  stack: Stack;
  containers: ContainerInfo[];
  containerStats: Record<string, ContainerStats>;
  containerHistory: Record<string, ContainerMinuteBucket[]>;
  agentHostIPs: string[];
  effectivePreview: string;
  stackVolumes: VolumeInfo[];
}

export interface StacksViewCache {
  hasLoadedStacks: boolean;
  hasLoadedUnmanaged: boolean;
  stacks: Stack[];
  unmanaged: UnmanagedContainer[];
  lastSelectedStackId: string | null;
  details: Map<string, CachedStackDetail>;
}

export const stacksViewCache: StacksViewCache = {
  hasLoadedStacks: false,
  hasLoadedUnmanaged: false,
  stacks: [],
  unmanaged: [],
  lastSelectedStackId: null,
  details: new Map<string, CachedStackDetail>(),
};
